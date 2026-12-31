package model

import (
	"bytes"
	"cmp"
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	commonRelay "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/types"

	"gorm.io/gorm"
)

type TaskStatus string

func (t TaskStatus) ToVideoStatus() string {
	var status string
	switch t {
	case TaskStatusNotStart, TaskStatusQueued, TaskStatusSubmitted:
		status = dto.VideoStatusQueued
	case TaskStatusInProgress:
		status = dto.VideoStatusInProgress
	case TaskStatusSuccess:
		status = dto.VideoStatusCompleted
	case TaskStatusFailure:
		status = dto.VideoStatusFailed
	default:
		status = dto.VideoStatusUnknown // Default fallback
	}
	return status
}

const (
	TaskStatusNotStart   TaskStatus = "NOT_START"
	TaskStatusSubmitted             = "SUBMITTED"
	TaskStatusQueued                = "QUEUED"
	TaskStatusInProgress            = "IN_PROGRESS"
	TaskStatusFailure               = "FAILURE"
	TaskStatusSuccess               = "SUCCESS"
	TaskStatusUnknown               = "UNKNOWN"
)

// TaskRefundLegacyCutoff separates tasks created before timeout refunds were
// introduced. Those legacy tasks are failed without an automatic refund.
const TaskRefundLegacyCutoff int64 = 1771718400 // 2026-02-22 00:00:00 UTC

type Task struct {
	ID        int64                 `json:"id" gorm:"primary_key;AUTO_INCREMENT"`
	CreatedAt int64                 `json:"created_at" gorm:"index"`
	UpdatedAt int64                 `json:"updated_at"`
	TaskID    string                `json:"task_id" gorm:"type:varchar(191);index"` // 第三方id，不一定有/ song id\ Task id
	Platform  constant.TaskPlatform `json:"platform" gorm:"type:varchar(30);index"` // 平台
	UserId    int                   `json:"user_id" gorm:"index"`
	Group     string                `json:"group" gorm:"type:varchar(50)"` // 修正计费用
	ChannelId int                   `json:"channel_id" gorm:"index"`
	// Quota is what the task was charged. While the refund of a failed task has
	// been paid but not logged yet, it is that refund as a negative number.
	Quota      int        `json:"quota"`
	Action     string     `json:"action" gorm:"type:varchar(40);index"` // 任务类型, song, lyrics, description-mode
	Status     TaskStatus `json:"status" gorm:"type:varchar(20);index"` // 任务状态
	FailReason string     `json:"fail_reason"`
	SubmitTime int64      `json:"submit_time" gorm:"index"`
	StartTime  int64      `json:"start_time" gorm:"index"`
	FinishTime int64      `json:"finish_time" gorm:"index"`
	Progress   string     `json:"progress" gorm:"type:varchar(20);index"`
	Properties Properties `json:"properties" gorm:"type:json"`
	Username   string     `json:"username,omitempty" gorm:"-"`
	// 禁止返回给用户，内部可能包含key等隐私信息
	PrivateData TaskPrivateData `json:"-" gorm:"column:private_data;type:json"`
	Data        json.RawMessage `json:"data" gorm:"type:json"`
}

func (t *Task) SetData(data any) {
	b, _ := common.Marshal(data)
	t.Data = json.RawMessage(b)
}

func (t *Task) GetData(v any) error {
	return common.Unmarshal(t.Data, &v)
}

type Properties struct {
	Input             string `json:"input"`
	UpstreamModelName string `json:"upstream_model_name,omitempty"`
	OriginModelName   string `json:"origin_model_name,omitempty"`
}

func (m *Properties) Scan(val any) error {
	bytesValue := jsonScanBytes(val)
	if len(bytesValue) == 0 {
		*m = Properties{}
		return nil
	}
	return common.Unmarshal(bytesValue, m)
}

func (m Properties) Value() (driver.Value, error) {
	if m == (Properties{}) {
		return nil, nil
	}
	// 必须返回 string 而非 []byte:PG simple protocol 下 []byte 按 bytea 编码,
	// 写 json 列会触发 SQLSTATE 22P02。
	b, err := common.Marshal(m)
	if err != nil {
		return nil, err
	}
	return string(b), nil
}

type TaskPrivateData struct {
	Key            string `json:"key,omitempty"`
	UpstreamTaskID string `json:"upstream_task_id,omitempty"` // 上游真实 task ID
	ResultURL      string `json:"result_url,omitempty"`       // 任务成功后的结果 URL（视频地址等）
	// Execution records safe, immutable request provenance. It lives next to
	// other private task state so public task DTOs cannot expose it by accident.
	Execution *TaskExecutionSnapshot `json:"execution,omitempty"`
	// 计费上下文：用于异步退款/差额结算（轮询阶段读取）
	BillingSource  string              `json:"billing_source,omitempty"`  // "wallet" 或 "subscription"
	SubscriptionId int                 `json:"subscription_id,omitempty"` // 订阅 ID，用于订阅退款
	TokenId        int                 `json:"token_id,omitempty"`        // 令牌 ID，用于令牌额度退款
	NodeName       string              `json:"node_name,omitempty"`       // 发起任务的节点名，轮询结算阶段据此归属日志而非最后查询节点
	BillingContext *TaskBillingContext `json:"billing_context,omitempty"` // 计费参数快照（用于轮询阶段重新计算）
	// WalletChargedAt is a unix second at or before the wallet charge of the
	// submit request; refunds pass it so that bonus accounting can tell whether
	// the charge was already attributed to a bonus grant. 0 for legacy tasks.
	WalletChargedAt int64 `json:"wallet_charged_at,omitempty"`
	// ResponsesBackground records that the openai_responses create request
	// asked for background:true. Every task is durable and survives client
	// disconnect regardless; this only echoes the protocol-level request
	// attribute back on retrieval snapshots.
	ResponsesBackground bool `json:"responses_background,omitempty"`
	// PluginState is plugin-owned cross-round data. Unlike Task.Data it is
	// only replaced when a hook explicitly returns state.
	PluginState json.RawMessage `json:"plugin_state,omitempty"`
	// PollFailures counts consecutive unrecognized or transient poll outcomes.
	PollFailures int `json:"poll_failures,omitempty"`
	// ResultDiscarded marks an immediate result delivered inline by openai_image
	// or a route with retainResult: false. Retrieval treats the task as missing.
	ResultDiscarded bool `json:"result_discarded,omitempty"`
	// CredentialAccount is the account of the plugin credential that
	// submitted the task, which polls the task and fetches its content.
	CredentialAccount string `json:"credential_account,omitempty"`
	// RequestPlugins is set when a request plugin instance may report the
	// task: the task reports once, at its final state.
	RequestPlugins *TaskRequestPlugins `json:"request_plugins,omitempty"`
	// RefundDue is stored together with the failure of a task, so that a refund
	// that did not go through is found again (GetTasksWithRefundDue) as long as
	// the quota is not 0. A failed task without it keeps its quota for a reason:
	// its usage was charged, or it is older than this field and may have been
	// refunded.
	RefundDue bool `json:"refund_due,omitempty"`
}

// TaskRequestPlugins is what the report of a task needs from its
// submission. The request id and path are in Execution; the model, group,
// user, channel and token are on the task.
type TaskRequestPlugins struct {
	// Instances are the ids of the report instances that matched.
	Instances   []string `json:"instances"`
	Format      string   `json:"format"`
	ChannelType int      `json:"channel_type,omitempty"`
	Attempt     int      `json:"attempt,omitempty"`
	Username    string   `json:"username,omitempty"`
	TokenName   string   `json:"token_name,omitempty"`
	// StartedAt is when the submission started, in Unix milliseconds.
	StartedAt int64 `json:"started_at"`
	// Request is the client body as a report shows it, inline media
	// replaced by references; null when it is not JSON or too large.
	Request json.RawMessage           `json:"request,omitempty"`
	Media   []jsplugin.TransformMedia `json:"media,omitempty"`
	// Record is the submission's public record.
	Record []commonRelay.RequestPluginRecord `json:"record,omitempty"`
}

type TaskExecutionSnapshot struct {
	RequestID   string              `json:"request_id,omitempty"`
	RequestPath string              `json:"request_path,omitempty"`
	TaskPlugin  *TaskPluginSnapshot `json:"task_plugin,omitempty"`
}

// TaskPluginSnapshot contains credential-free identity only. Plugin source,
// request/response payloads, and channel secrets must never be added here.
type TaskPluginSnapshot struct {
	Key        string                    `json:"key"`
	Name       string                    `json:"name"`
	Version    string                    `json:"version"`
	Author     *TaskPluginAuthorSnapshot `json:"author,omitempty"`
	APIVersion int                       `json:"api_version"`
	Generation uint64                    `json:"generation"`
}

type TaskPluginAuthorSnapshot struct {
	Name string `json:"name"`
	URL  string `json:"url,omitempty"`
}

// TaskBillingContext 记录任务提交时的计费参数，以便轮询阶段可以重新计算额度。
type TaskBillingContext struct {
	ModelPrice      float64                      `json:"model_price,omitempty"`       // 模型单价
	GroupRatio      float64                      `json:"group_ratio,omitempty"`       // 分组倍率
	ModelRatio      float64                      `json:"model_ratio,omitempty"`       // 模型倍率
	OtherRatios     map[string]float64           `json:"other_ratios,omitempty"`      // 附加倍率（时长、分辨率等）
	OriginModelName string                       `json:"origin_model_name,omitempty"` // 模型名称，必须为OriginModelName
	PerCallBilling  bool                         `json:"per_call_billing,omitempty"`  // 按次计费：跳过轮询阶段的差额结算
	TieredSnapshot  *billingexpr.BillingSnapshot `json:"tiered_snapshot,omitempty"`
}

// ResultRetrievable reports whether retrieval surfaces (native query routes,
// protocol retrieve endpoints, artifact projection) may serve this task.
func (t *Task) ResultRetrievable() bool {
	return !t.PrivateData.ResultDiscarded
}

// OriginModelName is the model that the client asked for. Older tasks have only
// the upstream's name for it.
func (t *Task) OriginModelName() string {
	if name := cmp.Or(t.Properties.OriginModelName, t.Properties.UpstreamModelName); name != "" {
		return name
	}
	var data struct {
		Model string `json:"model"`
	}
	_ = common.Unmarshal(t.Data, &data)
	return data.Model
}

// GetUpstreamTaskID 获取上游真实 task ID（用于与 provider 通信）
// 旧数据没有 UpstreamTaskID 时，TaskID 本身就是上游 ID
func (t *Task) GetUpstreamTaskID() string {
	if t.PrivateData.UpstreamTaskID != "" {
		return t.PrivateData.UpstreamTaskID
	}
	return t.TaskID
}

// GetResultURL 获取任务结果 URL（视频地址等）
// 新数据存在 PrivateData.ResultURL 中；旧数据回退到 FailReason（历史兼容）
func (t *Task) GetResultURL() string {
	if t.PrivateData.ResultURL != "" {
		if t.Status == TaskStatusFailure && common.PublicErrorText(t.PrivateData.ResultURL) != t.PrivateData.ResultURL {
			return ""
		}
		return t.PrivateData.ResultURL
	}
	if t.HasLegacyResultURL() {
		return t.FailReason
	}
	return ""
}

func (t *Task) HasLegacyResultURL() bool {
	if t.Status == TaskStatusFailure {
		return false
	}
	scheme, rest, ok := strings.Cut(strings.TrimSpace(t.FailReason), ":")
	return ok && (strings.EqualFold(scheme, "data") || strings.HasPrefix(rest, "//") &&
		(strings.EqualFold(scheme, "https") || strings.EqualFold(scheme, "http")))
}

// Older successful tasks use FailReason for their result URL.
func (t *Task) PublicFailReason() string {
	if t.Status == TaskStatusSuccess && t.HasLegacyResultURL() {
		return t.FailReason
	}
	return common.PublicErrorText(t.FailReason)
}

func (t *Task) PublicData() json.RawMessage {
	if t.Status == TaskStatusFailure && len(t.Data) > 0 {
		return json.RawMessage(common.PublicErrorFieldsJSON(string(t.Data)))
	}
	return t.Data
}

// GenerateTaskID 生成对外暴露的 task_xxxx 格式 ID
func GenerateTaskID() string {
	key, _ := common.GenerateRandomCharsKey(32)
	return "task_" + key
}

func (p *TaskPrivateData) Scan(val any) error {
	bytesValue := jsonScanBytes(val)
	if len(bytesValue) == 0 {
		return nil
	}
	return common.Unmarshal(bytesValue, p)
}

func (p TaskPrivateData) Value() (driver.Value, error) {
	if p.ResultDiscarded {
		// A plugin can return the inline image itself as the result URL.
		// The submit presenter and report still have the in-memory result.
		p.ResultURL = ""
	}
	if p.Key == "" && p.UpstreamTaskID == "" && p.ResultURL == "" &&
		p.Execution == nil && p.BillingSource == "" && p.SubscriptionId == 0 &&
		p.TokenId == 0 && p.NodeName == "" && p.BillingContext == nil &&
		!p.ResponsesBackground && len(p.PluginState) == 0 && p.PollFailures == 0 &&
		!p.ResultDiscarded && p.RequestPlugins == nil && !p.RefundDue {
		return nil, nil
	}
	// 同 Properties.Value:string 避免 PG simple protocol 的 bytea 编码。
	b, err := common.Marshal(p)
	if err != nil {
		return nil, err
	}
	return string(b), nil
}

// SyncTaskQueryParams 用于包含所有搜索条件的结构体，可以根据需求添加更多字段
type SyncTaskQueryParams struct {
	Platform       constant.TaskPlatform
	ChannelID      string
	TaskID         string
	UserID         string
	Action         string
	Status         string
	StartTimestamp int64
	EndTimestamp   int64
	UserIDs        []int
}

func InitTask(platform constant.TaskPlatform, relayInfo *commonRelay.RelayInfo) *Task {
	properties := Properties{}
	privateData := TaskPrivateData{}
	if relayInfo != nil && relayInfo.ChannelMeta != nil {
		credential, isCredential := jsplugin.ParseCredential(relayInfo.ChannelMeta.ApiKey)
		// A New API channel may rotate between several gateway tokens, and any
		// multi-key channel between its keys, so the task keeps the key that
		// submitted it and polls with the same identity. A plugin credential is
		// refreshed, which a copy would miss; its account finds it again.
		if relayInfo.ChannelMeta.ChannelType == constant.ChannelTypeGemini ||
			relayInfo.ChannelMeta.ChannelType == constant.ChannelTypeVertexAi ||
			relayInfo.ChannelMeta.ChannelType == constant.ChannelTypeNewAPI ||
			relayInfo.ChannelMeta.ChannelIsMultiKey && !isCredential {
			privateData.Key = relayInfo.ChannelMeta.ApiKey
		}
		if relayInfo.ChannelMeta.ChannelType == constant.ChannelTypeTaskPlugin && isCredential {
			privateData.CredentialAccount = credential.AccountID
		}
		if relayInfo.UpstreamModelName != "" {
			properties.UpstreamModelName = relayInfo.UpstreamModelName
		}
		if relayInfo.OriginModelName != "" {
			properties.OriginModelName = relayInfo.OriginModelName
		}
	}

	// 使用预生成的公开 ID（如果有），否则新生成
	taskID := ""
	if relayInfo.TaskRelayInfo != nil && relayInfo.TaskRelayInfo.PublicTaskID != "" {
		taskID = relayInfo.TaskRelayInfo.PublicTaskID
	} else {
		taskID = GenerateTaskID()
	}

	t := &Task{
		TaskID:      taskID,
		UserId:      relayInfo.UserId,
		Group:       relayInfo.UsingGroup,
		SubmitTime:  time.Now().Unix(),
		Status:      TaskStatusNotStart,
		Progress:    "0%",
		ChannelId:   relayInfo.ChannelId,
		Platform:    platform,
		Properties:  properties,
		PrivateData: privateData,
	}
	return t
}

func (queryParams SyncTaskQueryParams) apply(query *gorm.DB) *gorm.DB {
	if queryParams.ChannelID != "" {
		query = query.Where("channel_id = ?", queryParams.ChannelID)
	}
	if queryParams.Platform != "" {
		query = query.Where("platform = ?", queryParams.Platform)
	}
	if queryParams.UserID != "" {
		query = query.Where("user_id = ?", queryParams.UserID)
	}
	if len(queryParams.UserIDs) != 0 {
		query = query.Where("user_id in (?)", queryParams.UserIDs)
	}
	if queryParams.TaskID != "" {
		query = query.Where("task_id = ?", queryParams.TaskID)
	}
	if queryParams.Action != "" {
		query = query.Where("action = ?", queryParams.Action)
	}
	if queryParams.Status != "" {
		query = query.Where("status = ?", queryParams.Status)
	}
	if queryParams.StartTimestamp != 0 {
		query = query.Where("submit_time >= ?", queryParams.StartTimestamp)
	}
	if queryParams.EndTimestamp != 0 {
		query = query.Where("submit_time <= ?", queryParams.EndTimestamp)
	}
	return query
}

// ofUser leaves out the filters that only administrators have.
func (queryParams SyncTaskQueryParams) ofUser() SyncTaskQueryParams {
	queryParams.ChannelID, queryParams.UserID, queryParams.UserIDs = "", "", nil
	return queryParams
}

func TaskGetAllUserTask(userId int, startIdx int, num int, queryParams SyncTaskQueryParams) (tasks []*Task, err error) {
	db, cancel := quotaDataDB()
	defer cancel()
	// Task lists never render the persisted upstream snapshot; the dashboard
	// loads media through the artifacts endpoint instead.
	query := queryParams.ofUser().apply(db.Where("user_id = ?", userId)).Omit("channel_id", "data")
	err = query.Order("id desc").Limit(num).Offset(startIdx).Find(&tasks).Error
	return tasks, logPageError(err, err)
}

func TaskGetAllTasks(startIdx int, num int, queryParams SyncTaskQueryParams) (tasks []*Task, err error) {
	db, cancel := quotaDataDB()
	defer cancel()
	order := "id desc"
	if queryParams.ChannelID+queryParams.UserID+queryParams.TaskID == "" && len(queryParams.UserIDs) == 0 {
		order = newestTasksFirst(queryParams.EndTimestamp, time.Now().Unix())
	}
	err = queryParams.apply(db).Omit("data").Order(order).Limit(num).Offset(startIdx).Find(&tasks).Error
	return tasks, logPageError(err, err)
}

// newestTasksFirst is the order of a list of all users' tasks or drawings until
// end, 0 for all; both times have the unit of submit_time. In the order of the
// ids the database would go through everything that is newer than a past period.
func newestTasksFirst(end int64, now int64) string {
	if end != 0 && end < now {
		return "submit_time desc, id desc"
	}
	return "id desc"
}

// countTasks counts the tasks or drawings query matches up to LogCountCap, for a
// few seconds. atLeast reports that more match, or may match.
func countTasks(query *gorm.DB) (total int64, atLeast bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), logSearchTime+logTimeoutMargin)
	defer cancel()
	db := DB.WithContext(ctx)
	matching := query.WithContext(ctx).Select("1").Limit(LogCountCap + 1)
	err = db.Table("(?) AS matching", matching).Select(quotaDataColumns(db, "count(*)", "")).Scan(&total).Error
	if err != nil && logPageError(err, nil) != nil {
		return 0, true, nil // the list is of use without its total
	}
	if total > int64(LogCountCap) {
		return int64(LogCountCap), true, err
	}
	return total, false, err
}

// FillTaskUsernames sets the present name of each task's user, also of a
// deleted one, with one query for all of them.
func FillTaskUsernames(tasks []*Task) error {
	if len(tasks) == 0 {
		return nil
	}
	userIds := types.NewSet[int]()
	for _, task := range tasks {
		userIds.Add(task.UserId)
	}
	names, err := usernamesByIds(userIds.Items())
	if err != nil {
		return err
	}
	for _, task := range tasks {
		task.Username = names[task.UserId]
	}
	return nil
}

// unfinishedTasks keeps tasks whose status is neither FAILURE nor SUCCESS.
// It writes the condition as the ranges around the two terminal statuses
// (FAILURE sorts before SUCCESS), so the database reads only unfinished rows
// from the status index instead of scanning every finished task.
func unfinishedTasks(tx *gorm.DB) *gorm.DB {
	return tx.Where("status < ? OR (status > ? AND status < ?) OR status > ?",
		TaskStatusFailure, TaskStatusFailure, TaskStatusSuccess, TaskStatusSuccess)
}

func GetTimedOutUnfinishedTasks(cutoffUnix int64, limit int) []*Task {
	var tasks []*Task
	err := DB.Scopes(unfinishedTasks).
		Where("submit_time < ?", cutoffUnix).
		Order("submit_time").
		Limit(limit).
		Find(&tasks).Error
	if err != nil {
		return nil
	}
	return tasks
}

func GetAllUnFinishSyncTasks(limit int) []*Task {
	var tasks []*Task
	var err error
	// Upstream progress can reach 100% before the task enters a terminal state.
	err = DB.Scopes(unfinishedTasks).Limit(limit).Order("id").Find(&tasks).Error
	if err != nil {
		return nil
	}
	return tasks
}

// HasUnfinishedSyncTasks reports whether at least one async (Suno/video) task is
// still in progress. It is a cheap existence check (LIMIT 1) used to decide
// whether the async_task_poll system task needs to run; when no task is pending
// the scheduler skips creating a row entirely.
func HasUnfinishedSyncTasks() bool {
	var id int64
	err := DB.Model(&Task{}).
		Scopes(unfinishedTasks).
		Limit(1).
		Pluck("id", &id).Error
	return err == nil && id != 0
}

func GetByOnlyTaskId(taskId string) (*Task, bool, error) {
	if taskId == "" {
		return nil, false, nil
	}
	var task *Task
	var err error
	err = DB.Where("task_id = ?", taskId).First(&task).Error
	exist, err := RecordExist(err)
	if err != nil {
		return nil, false, err
	}
	return task, exist, err
}

// GetUniqueByOnlyTaskId resolves a public task identifier only when exactly one
// row owns it. Historical task identifiers were not globally unique, so
// capability-based reads must fail closed instead of selecting an arbitrary
// tenant's row.
func GetUniqueByOnlyTaskId(taskId string) (*Task, bool, error) {
	if taskId == "" {
		return nil, false, nil
	}
	var tasks []*Task
	if err := DB.Where("task_id = ?", taskId).Order("id").Limit(2).Find(&tasks).Error; err != nil {
		return nil, false, err
	}
	if len(tasks) != 1 {
		return nil, false, nil
	}
	return tasks[0], true, nil
}

func GetByTaskId(userId int, taskId string) (*Task, bool, error) {
	if taskId == "" {
		return nil, false, nil
	}
	var task *Task
	var err error
	err = DB.Where("user_id = ? and task_id = ?", userId, taskId).
		First(&task).Error
	exist, err := RecordExist(err)
	if err != nil {
		return nil, false, err
	}
	return task, exist, err
}

func GetByTaskIdsForPlatforms(userID int, platforms []constant.TaskPlatform, taskIDs []string) ([]*Task, error) {
	if len(platforms) == 0 || len(taskIDs) == 0 {
		return nil, nil
	}
	var tasks []*Task
	err := DB.
		Where("user_id = ? AND platform IN ? AND task_id IN ?", userID, platforms, taskIDs).
		Find(&tasks).Error
	if err != nil {
		return nil, err
	}
	return tasks, nil
}

// GetTaskForProtocolObservation reloads one public task through the ownership
// boundary used by long-lived plugin protocol observers. A missing task,
// foreign user, and wrong plugin platform are deliberately indistinguishable.
func GetTaskForProtocolObservation(ctx context.Context, userID int, platform constant.TaskPlatform, taskID string) (*Task, bool, error) {
	if taskID == "" {
		return nil, false, nil
	}
	var task Task
	err := DB.WithContext(ctx).
		Where("user_id = ? AND platform = ? AND task_id = ?", userID, platform, taskID).
		First(&task).Error
	exists, err := RecordExist(err)
	if err != nil || !exists {
		return nil, exists, err
	}
	return &task, true, nil
}

func (Task *Task) Insert() error {
	return Task.InsertWithContext(context.Background())
}

// InsertWithContext creates the row. omitColumns are left out of the INSERT
// (for example "data" when the submit route discards the upstream snapshot)
// while the in-memory task keeps its values for presentation.
//
// The error matters for the money: a submission that was not stored is
// refunded, one that was stored is refunded when the task fails. With
// IsWriteResultUnknown the database has not told yet which one it is
// (AwaitInsertResult).
func (Task *Task) InsertWithContext(ctx context.Context, omitColumns ...string) error {
	err := RepeatFailedWrite(func() error {
		return transactOn(DB.WithContext(ctx), func(tx *gorm.DB) error {
			if len(omitColumns) > 0 {
				tx = tx.Omit(omitColumns...)
			}
			return tx.Create(Task).Error
		})
	})
	if IsWriteResultUnknown(err) {
		return findInsertedRow(err, Task.find)
	}
	return err
}

// TaskInsertLookAgainAfter is the pause between two looks for the row of an
// INSERT without an answer.
var TaskInsertLookAgainAfter = 2 * time.Second

// taskInsertAwaitedFor is how long AwaitInsertResult asks a database that does
// not answer. A failover or restart takes minutes at most.
const taskInsertAwaitedFor = 15 * time.Minute

// findInsertedRow settles insertErr, an INSERT whose COMMIT got no answer. find
// looks for the row by something only this INSERT wrote and takes over its id.
// The row must be missing twice, in case the server was still at the COMMIT. When
// the database does not answer, insertErr stays as it is.
func findInsertedRow(insertErr error, find func() error) error {
	for look := range 2 {
		if look > 0 {
			time.Sleep(TaskInsertLookAgainAfter)
		}
		if err := find(); err == nil {
			return nil
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return insertErr
		}
	}
	return undoneTransactionError{insertErr}
}

// awaitInsertedRow is findInsertedRow until the database answers. The result is
// still unknown when it stays away for too long.
func awaitInsertedRow(insertErr error, find func() error) error {
	for started := time.Now(); ; time.Sleep(TaskInsertLookAgainAfter) {
		insertErr = findInsertedRow(insertErr, find)
		if !IsWriteResultUnknown(insertErr) || time.Since(started) >= taskInsertAwaitedFor {
			return insertErr
		}
	}
}

// find looks for the row of the task, whose id is this submission's own.
func (Task *Task) find() error {
	var stored struct{ ID int64 }
	err := DB.Model(Task).Select("id").Where("task_id = ? AND user_id = ?", Task.TaskID, Task.UserId).Take(&stored).Error
	if err == nil {
		Task.ID = stored.ID
	}
	return err
}

// AwaitInsertResult asks the database, until it answers, whether the row of an
// InsertWithContext with an unknown result was stored: nil when it was.
func (Task *Task) AwaitInsertResult(insertErr error) error {
	return awaitInsertedRow(insertErr, Task.find)
}

type taskSnapshot struct {
	Status       TaskStatus
	Progress     string
	StartTime    int64
	FinishTime   int64
	FailReason   string
	ResultURL    string
	Data         json.RawMessage
	PluginState  json.RawMessage
	PollFailures int
}

func (s taskSnapshot) Equal(other taskSnapshot) bool {
	return s.Status == other.Status &&
		s.Progress == other.Progress &&
		s.StartTime == other.StartTime &&
		s.FinishTime == other.FinishTime &&
		s.FailReason == other.FailReason &&
		s.ResultURL == other.ResultURL &&
		bytes.Equal(s.Data, other.Data) &&
		bytes.Equal(s.PluginState, other.PluginState) &&
		s.PollFailures == other.PollFailures
}

func (t *Task) Snapshot() taskSnapshot {
	return taskSnapshot{
		Status:       t.Status,
		Progress:     t.Progress,
		StartTime:    t.StartTime,
		FinishTime:   t.FinishTime,
		FailReason:   t.FailReason,
		ResultURL:    t.PrivateData.ResultURL,
		Data:         t.Data,
		PluginState:  t.PrivateData.PluginState,
		PollFailures: t.PrivateData.PollFailures,
	}
}

func (Task *Task) Update() error {
	var err error
	err = DB.Save(Task).Error
	return err
}

func (t *Task) UpdateQuota() error {
	return repeatTransaction(func(tx *gorm.DB) error { return tx.Model(t).Update("quota", t.Quota).Error })
}

// errTaskQuotaSettled: the task has been settled or refunded meanwhile.
var errTaskQuotaSettled = errors.New("the quota of the task has changed since")

// RecordCharge stores what a submitted task was really charged, unless a poller
// has settled the task meanwhile. It writes only the quota: the poller may have
// stored the result of the task, or that its refund is due, which then is quota.
func (t *Task) RecordCharge(quota int) error {
	err := repeatTransaction(func(tx *gorm.DB) error {
		result := tx.Model(&Task{}).Where("id = ? AND quota = ?", t.ID, t.Quota).Update("quota", quota)
		if result.Error == nil && result.RowsAffected == 0 {
			return errTaskQuotaSettled
		}
		return result.Error
	})
	if err == nil {
		t.Quota = quota
	}
	return err
}

// ClearRefundDue records that a failed task keeps what it was charged.
func (t *Task) ClearRefundDue() error {
	t.PrivateData.RefundDue = false
	return repeatTransaction(func(tx *gorm.DB) error { return tx.Model(t).Update("private_data", t.PrivateData).Error })
}

// ReturnQuota lowers the quota of the task to remaining and gives the rest back
// to the wallet or subscription that paid it, and to the token, in one
// transaction. Only the call that still finds the stored quota as it knows it
// pays, so the refund counts once however often it is called: paid is false when
// another call was first.
func (t *Task) ReturnQuota(remaining int) (paid bool, err error) {
	return t.returnQuota(t.Quota-remaining, remaining)
}

// RefundAll is ReturnQuota for a failed task, which gets back all it was
// charged. When a later pass would find the task again (RefundDue), its quota is
// the negative amount until FinishRefund, for the case that this call does not
// get to what follows the refund.
func (t *Task) RefundAll() (paid bool, err error) {
	if t.PrivateData.RefundDue {
		return t.returnQuota(t.Quota, -t.Quota)
	}
	return t.returnQuota(t.Quota, 0)
}

func (t *Task) returnQuota(amount int, stored int) (paid bool, err error) {
	if amount <= 0 {
		return false, errors.New("the returned quota must be positive")
	}
	fromWallet := t.PrivateData.BillingSource != "free_group" && (t.PrivateData.BillingSource != "subscription" || t.PrivateData.SubscriptionId <= 0)
	toToken := t.PrivateData.BillingSource != "free_group" && t.PrivateData.TokenId > 0
	err = repeatTransaction(func(tx *gorm.DB) error {
		result := tx.Model(&Task{}).Where("id = ? AND quota = ?", t.ID, t.Quota).UpdateColumn("quota", stored)
		if paid = result.RowsAffected > 0; result.Error != nil || !paid {
			return result.Error
		}
		if fromWallet {
			done, err := refundUnsettledChargeTx(tx, t.UserId, amount, t.PrivateData.WalletChargedAt)
			if err == nil && !done {
				err = refundSettledChargeTx(tx, t.UserId, amount, t.PrivateData.WalletChargedAt)
			}
			if err != nil {
				return err
			}
		} else if t.PrivateData.BillingSource == "subscription" {
			if err := postConsumeUserSubscriptionDeltaTx(tx, t.PrivateData.SubscriptionId, -int64(amount)); err != nil {
				return err
			}
		}
		if toToken {
			return changeTokenQuotaTx(tx, t.PrivateData.TokenId, amount)
		}
		return nil
	})
	if IsWriteResultUnknown(err) {
		// The COMMIT got no answer. The quota changes only together with the
		// refund, so the stored one tells whether it went through.
		if t.quotaIs(stored) {
			err = nil
		}
	}
	if err != nil {
		return false, err
	}
	t.Quota = stored
	if paid {
		userID, tokenID := 0, 0
		if fromWallet {
			userID = t.UserId
		}
		if toToken {
			tokenID = t.PrivateData.TokenId
		}
		creditCachedQuota(userID, tokenID, amount)
	}
	return paid, nil
}

// creditCachedQuota adds what a transaction gave back to the cached balances of
// the user and the token; an id of 0 leaves that one out.
func creditCachedQuota(userID int, tokenID int, amount int) {
	if !common.RedisEnabled {
		return
	}
	if userID > 0 {
		if err := cacheIncrUserQuota(userID, int64(amount)); err != nil {
			common.SysLog(common.LogText("failed to increase user quota: %s", err.Error()))
		}
	}
	if tokenID > 0 {
		token, err := GetTokenById(tokenID)
		if err == nil {
			_, err = cacheApplyTokenQuotaDelta(token.Id, token.Key, int64(amount))
		}
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			common.SysLog(common.LogText("failed to increase token quota: %s", err.Error()))
		}
	}
}

// quotaIs tells whether quota is certainly the stored one.
func (t *Task) quotaIs(quota int) bool {
	var row Task
	err := DB.Select("quota").Where("id = ?", t.ID).Take(&row).Error
	return err == nil && row.Quota == quota
}

// FinishRefund takes the refund that RefundAll paid off the quota of the task.
// What is left to do, the usage counters and the log, is for the one call that
// returns true.
func (t *Task) FinishRefund() (first bool, err error) {
	err = repeatTransaction(func(tx *gorm.DB) error {
		result := tx.Model(&Task{}).Where("id = ? AND quota = ?", t.ID, t.Quota).UpdateColumn("quota", 0)
		first = result.RowsAffected > 0
		return result.Error
	})
	if IsWriteResultUnknown(err) && t.quotaIs(0) {
		err = nil
	}
	if err != nil {
		return false, err
	}
	t.Quota = 0
	return first, nil
}

const (
	// taskRefundDueFor is how long the refund of a failed task is tried.
	taskRefundDueFor = 3 * 24 * time.Hour
	// taskRefundDueAfter leaves the task to whoever failed it, who settles it
	// right after; its statements have given up by then.
	taskRefundDueAfter = 10 * time.Minute
)

// GetTasksWithRefundDue returns failed tasks whose refund did not go through, or
// was not logged, the oldest first, without those of the users in except.
func GetTasksWithRefundDue(limit int, except []int) ([]*Task, error) {
	now := time.Now()
	// Only the creation time is both indexed and always this server's own. A
	// task fails at the latest when it times out.
	createdAfter := now.Add(-taskRefundDueFor - time.Duration(max(constant.TaskTimeoutMinutes, 3*24*60))*time.Minute)
	marker := `CAST(private_data AS TEXT) LIKE '%"refund_due":true%'`
	if common.UsingMainDatabase(common.DatabaseTypeMySQL) {
		marker = `CAST(private_data AS CHAR) LIKE '%"refund_due": true%'`
	}
	query := DB.Omit("data").
		Where("created_at >= ? AND status = ? AND quota <> 0", createdAfter.Unix(), TaskStatusFailure).
		Where("updated_at >= ? AND updated_at <= ?", now.Add(-taskRefundDueFor).Unix(), now.Add(-taskRefundDueAfter).Unix()).
		Where(marker)
	if len(except) > 0 {
		query = query.Where("user_id NOT IN ?", except)
	}
	var tasks []*Task
	if err := query.Order("id").Limit(limit).Find(&tasks).Error; err != nil {
		return nil, err
	}
	// The text may also come from the request a plugin kept.
	return slices.DeleteFunc(tasks, func(task *Task) bool { return !task.PrivateData.RefundDue }), nil
}

// UpdateWithStatus performs a conditional UPDATE guarded by fromStatus (CAS).
// Returns (true, nil) if this caller won the update, (false, nil) if
// another process already moved the task out of fromStatus. MySQL commonly
// reports changed rows rather than matched rows, so a same-value no-op update
// can also return false even when the status predicate still matched.
//
// Uses Model().Select("*").Updates() instead of Save() because GORM's Save
// falls back to INSERT ON CONFLICT when the WHERE-guarded UPDATE matches
// zero rows, which silently bypasses the CAS guard.
//
// The quota is not written: it changes only together with the money, and t may
// have been read before that. An unfinished task that fails here is stored with
// its refund due; one that had succeeded was delivered and stays charged.
func (t *Task) UpdateWithStatus(fromStatus TaskStatus) (bool, error) {
	if t.Status == TaskStatusFailure && fromStatus != TaskStatusFailure && fromStatus != TaskStatusSuccess {
		t.PrivateData.RefundDue = true
	}
	return t.updateWithStatus(fromStatus, "quota")
}

// EndWithoutRefund is UpdateWithStatus for a task that fails without a refund:
// its quota is dropped together with the status.
func (t *Task) EndWithoutRefund(fromStatus TaskStatus) (bool, error) {
	t.Quota = 0
	return t.updateWithStatus(fromStatus)
}

// updateWithStatus does not repeat a failed write: the next polling pass asks
// the upstream again, and the tasks behind this one would wait.
func (t *Task) updateWithStatus(fromStatus TaskStatus, omitColumns ...string) (won bool, err error) {
	err = transact(func(tx *gorm.DB) error {
		result := tx.Model(t).Where("status = ?", fromStatus).Select("*").Omit(omitColumns...).Updates(t)
		won = result.RowsAffected > 0
		return result.Error
	})
	return won && err == nil, err
}

type TaskQuotaUsage struct {
	Mode  string  `json:"mode"`
	Count float64 `json:"count"`
}

// TaskCountAllTasks counts the tasks that match, as countTasks does (admin usage).
func TaskCountAllTasks(queryParams SyncTaskQueryParams) (total int64, atLeast bool, err error) {
	return countTasks(queryParams.apply(DB.Model(&Task{})))
}

// TaskCountAllUserTask counts the tasks of a user that match.
func TaskCountAllUserTask(userId int, queryParams SyncTaskQueryParams) (total int64, atLeast bool, err error) {
	return countTasks(queryParams.ofUser().apply(DB.Model(&Task{}).Where("user_id = ?", userId)))
}

func (t *Task) ToOpenAIVideo() *dto.OpenAIVideo {
	openAIVideo := dto.NewOpenAIVideo()
	openAIVideo.ID = t.TaskID
	openAIVideo.Status = t.Status.ToVideoStatus()
	openAIVideo.Model = t.Properties.OriginModelName
	openAIVideo.SetProgressStr(t.Progress)
	openAIVideo.CreatedAt = t.CreatedAt
	if t.Status == TaskStatusSuccess {
		if t.FinishTime != 0 {
			openAIVideo.CompletedAt = t.FinishTime
		} else {
			openAIVideo.CompletedAt = t.UpdatedAt
		}
	}
	return openAIVideo
}
