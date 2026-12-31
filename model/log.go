package model

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/types"

	"github.com/gin-gonic/gin"
	"github.com/go-sql-driver/mysql"

	"gorm.io/gorm"
)

func applyExplicitLogTextFilter(tx *gorm.DB, column string, value string) (*gorm.DB, error) {
	if value == "" {
		return tx, nil
	}
	if strings.Contains(value, "%") {
		condition, pattern, err := buildLogLikeCondition(column, value)
		if err != nil {
			return nil, err
		}
		return tx.Where(condition, pattern), nil
	}
	return tx.Where(column+" = ?", value), nil
}

// logUserId returns the id of the account that has the username now: the logs
// are indexed by user and time. It is 0 when no account has it, or it is a
// pattern; the logs written under that name are searched then.
func logUserId(username string) (userId int, err error) {
	if username == "" || strings.Contains(username, "%") {
		return 0, nil
	}
	err = DB.Unscoped().Model(&User{}).Where("username = ?", username).Limit(1).Select("id").Scan(&userId).Error
	return userId, err
}

// logPageTimeout bounds what the log pages ask of the logs. Without it a search
// of a long period goes on in MySQL for minutes after its page was closed,
// slows everybody down and keeps the table from being altered. Tests lower it.
var logPageTimeout = 30 * time.Second

// logTimeoutMargin is how much later the context of a query ends than MySQL
// itself ends it (logPageColumns): a connection whose context ends is lost.
const logTimeoutMargin = time.Second

// logPageDB is LOG_DB for one page of logs or its statistics.
func logPageDB() (*gorm.DB, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.Background(), logPageTimeout+logTimeoutMargin)
	return LOG_DB.WithContext(ctx), cancel
}

// logPageColumns selects columns within what is left of the time of db, with
// hint among the optimizer hints of the query. MySQL reads only one comment of
// hints, right after the first SELECT.
func logPageColumns(db *gorm.DB, columns string, hint string) string {
	if !common.UsingLogDatabase(common.DatabaseTypeMySQL) {
		return columns
	}
	left := logPageTimeout
	if deadline, ok := db.Statement.Context.Deadline(); ok {
		// 0 would be no limit.
		left = max(time.Until(deadline)-logTimeoutMargin, time.Millisecond)
	}
	return fmt.Sprintf("/*+ MAX_EXECUTION_TIME(%d) %s */ %s", left.Milliseconds(), hint, columns)
}

// ErrLogSearchTooLong reports that a log page or its statistics hit
// logPageTimeout. Asking again would take as long.
var ErrLogSearchTooLong = common.NewMessage("Searching the logs took too long. Choose a shorter period.")

// logPageError returns ErrLogSearchTooLong when err means that, else fallback.
func logPageError(err error, fallback error) error {
	const queryTimeout = 3024
	var mysqlErr *mysql.MySQLError
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &mysqlErr) && mysqlErr.Number == queryTimeout {
		return ErrLogSearchTooLong
	}
	return fallback
}

// pageIndex names the indexes that find the ids of a page (searchIndexes),
// separated by commas. It is empty when the logs are read directly.
func (f LogFilter) pageIndex(userId int) string {
	indexes, _ := f.searchIndexes(userId)
	return strings.Join(indexes, ", ")
}

func buildLogLikeCondition(column string, value string) (string, string, error) {
	if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		pattern, err := sanitizeClickHouseLikePattern(value)
		if err != nil {
			return "", "", err
		}
		return column + " LIKE ?", pattern, nil
	}

	pattern, err := sanitizeLikePattern(value)
	if err != nil {
		return "", "", err
	}
	return column + " LIKE ? ESCAPE '!'", pattern, nil
}

func sanitizeClickHouseLikePattern(input string) (string, error) {
	input = strings.ReplaceAll(input, `\`, `\\`)
	input = strings.ReplaceAll(input, `_`, `\_`)

	if err := validateLikePattern(input); err != nil {
		return "", err
	}
	return input, nil
}

// Log is a usage log. The index of a filter goes on with created_at, id and type,
// so that it finds the newest logs of a value, also those of one type, without
// reading the others. The user is in it too, for the logs of one user with that
// value: one with very many logs may have none of them. The quota is for the
// statistics; LogHourUsage has it for all users.
//
// On a table that is there already, the migration leaves the index of a name as it
// is; BuildLargeIndexes builds it again. index_username_model_name had the model
// and the username before, which nothing asks for together any more. Now it has
// the logs of a model on a channel; under another name it would be one more.
type Log struct {
	Id                int    `json:"id" gorm:"index:idx_created_at_id,priority:2;index:idx_user_id_id,priority:2;index:idx_created_at_type,priority:3;index:idx_logs_user_id,priority:3;index:idx_logs_username,priority:3;index:idx_logs_token_name,priority:3;index:idx_logs_model_name,priority:3;index:idx_logs_channel_id,priority:3;index:idx_logs_group,priority:3;index:index_username_model_name,priority:4"`
	UserId            int    `json:"user_id" gorm:"index:idx_logs_user_id,priority:1;index:idx_user_id_id,priority:1;index:idx_created_at_type,priority:4;index:idx_logs_token_name,priority:5;index:idx_logs_model_name,priority:5;index:idx_logs_channel_id,priority:5;index:idx_logs_group,priority:5"`
	CreatedAt         int64  `json:"created_at" gorm:"bigint;index:idx_created_at_id,priority:1;index:idx_created_at_type,priority:2;index:idx_logs_user_id,priority:2;index:idx_logs_username,priority:2;index:idx_logs_token_name,priority:2;index:idx_logs_model_name,priority:2;index:idx_logs_channel_id,priority:2;index:idx_logs_group,priority:2;index:index_username_model_name,priority:3"`
	Type              int    `json:"type" gorm:"index:idx_created_at_type,priority:1;index:idx_logs_user_id,priority:4;index:idx_logs_username,priority:4;index:idx_logs_token_name,priority:4;index:idx_logs_model_name,priority:4;index:idx_logs_channel_id,priority:4;index:idx_logs_group,priority:4;index:index_username_model_name,priority:5"`
	Content           string `json:"content"`
	Username          string `json:"username" gorm:"index:idx_logs_username,priority:1;default:''"`
	TokenName         string `json:"token_name" gorm:"index:idx_logs_token_name,priority:1;default:''"`
	ModelName         string `json:"model_name" gorm:"index:idx_logs_model_name,priority:1;index:index_username_model_name,priority:1;default:''"`
	Quota             int    `json:"quota" gorm:"default:0;index:idx_logs_username,priority:5;index:idx_logs_token_name,priority:6;index:idx_logs_model_name,priority:6;index:idx_logs_channel_id,priority:6;index:idx_logs_group,priority:6"`
	PromptTokens      int    `json:"prompt_tokens" gorm:"default:0"`
	CompletionTokens  int    `json:"completion_tokens" gorm:"default:0"`
	UseTime           int    `json:"use_time" gorm:"default:0"`
	IsStream          bool   `json:"is_stream"`
	ChannelId         int    `json:"channel" gorm:"index:idx_logs_channel_id,priority:1;index:index_username_model_name,priority:2"`
	ChannelName       string `json:"channel_name" gorm:"->"`
	TokenId           int    `json:"token_id" gorm:"default:0;index"`
	Group             string `json:"group" gorm:"index:idx_logs_group,priority:1"`
	Ip                string `json:"ip" gorm:"index;default:''"`
	RequestId         string `json:"request_id,omitempty" gorm:"type:varchar(64);index:idx_logs_request_id;default:''"`
	UpstreamRequestId string `json:"upstream_request_id,omitempty" gorm:"type:varchar(128);index:idx_logs_upstream_request_id;default:''"`
	Other             string `json:"other"`
}

// don't use iota, avoid change log type value
const (
	LogTypeUnknown = 0
	LogTypeTopup   = 1
	LogTypeConsume = 2
	LogTypeManage  = 3
	LogTypeSystem  = 4
	LogTypeError   = 5
	LogTypeRefund  = 6
	LogTypeLogin   = 7
)

// RechargeLogTypes are the log types holding recharge records: online and
// manual top-ups, redemptions, subscription purchases and administrator quota
// adjustments (type 1), and legacy administrator quota changes (type 3).
var RechargeLogTypes = []int{LogTypeTopup, LogTypeManage}

func ensureLogRequestId(log *Log) {
	if log != nil && log.RequestId == "" {
		log.RequestId = common.NewRequestId()
	}
}

// createLog inserts one log row outside gorm's default transaction: a
// single-row INSERT is atomic and Log has no hooks, and the transaction cost
// every relay request three more database round trips (BEGIN, the prepared
// statement inside it, COMMIT) on top of the INSERT.
//
// A ClickHouse log database keeps the transaction: gorm's ClickHouse dialect
// inserts through a prepared batch that clickhouse-go sends only when the
// transaction commits, so outside one the row is dropped without an error.
//
// A row that was certainly not written is sent once more, unless the first
// attempt took so long that the database is probably away: the answer of a
// request ends only after its log.
func createLog(log *Log) error {
	ensureLogRequestId(log)
	if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		return LOG_DB.Create(log).Error
	}
	begin := time.Now()
	err := autocommit(LOG_DB).Create(log).Error
	if err == nil || !writeMayBeRepeated(err) || time.Since(begin) > time.Second {
		return err
	}
	time.Sleep(writeRepeatPause)
	return autocommit(LOG_DB).Create(log).Error
}

func clickHouseLogOrder(prefix string) string {
	return prefix + "created_at desc, " + prefix + "request_id desc"
}

func assignDisplayLogIds(logs []*Log, startIdx int) {
	for i := range logs {
		logs[i].Id = startIdx + i + 1
	}
}

func formatUserLogs(logs []*Log, startIdx int) {
	for i := range logs {
		logs[i].ChannelName = ""
		logs[i].format(logOtherVisibilityUser, false)
	}
	assignDisplayLogIds(logs, startIdx)
}

// AdminLogFormat returns what shapes the logs of all users for an administrator:
// it removes root-only diagnostics while retaining operational admin_info. With
// ops, for ops:read, the diagnostics stay, but for what is for root alone. With
// requestDetails, for request_detail:read, a log shows that its request has a
// detailed log.
func AdminLogFormat(ops bool, requestDetails bool) func([]*Log) {
	visibility := logOtherVisibilityAdmin
	if ops {
		visibility = logOtherVisibilityOps
	}
	return func(logs []*Log) {
		for i := range logs {
			logs[i].format(visibility, requestDetails)
		}
	}
}

// FormatRootLogs normalizes legacy metadata into the current scoped shape
// without removing root-only diagnostics. It is for root alone.
func FormatRootLogs(logs []*Log) {
	for i := range logs {
		logs[i].format(logOtherVisibilityRoot, true)
	}
}

func GetLogByTokenId(tokenId int) (logs []*Log, err error) {
	order := "id desc"
	if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		order = clickHouseLogOrder("")
	}
	err = LOG_DB.Model(&Log{}).Where("token_id = ?", tokenId).Order(order).Limit(common.MaxRecentItems).Find(&logs).Error
	formatUserLogs(logs, 0)
	return logs, err
}

// RecordLog writes a log whose content is the given parts in order.
func RecordLog(userId int, logType int, content ...*common.Message) {
	if logType == LogTypeConsume && !common.LogConsumeEnabled {
		return
	}
	username, _ := GetUsernameById(userId, false)
	other := NewLogOther()
	log := &Log{
		UserId:    userId,
		Username:  username,
		CreatedAt: common.GetTimestamp(),
		Type:      logType,
		Content:   other.setContent(content),
		Other:     other.JSONString(),
	}
	err := createLog(log)
	if err != nil {
		common.SysLog(common.LogText("failed to record log: %s", err.Error()))
	}
}

// RecordLogWithAdminInfo stores operator metadata under other.admin_info and
// an optional, user-visible operation descriptor under other.op for localization.
func RecordLogWithAdminInfo(userId int, logType int, content string, adminInfo *AuditAdminInfo, operation *AuditOperation, request ...*gin.Context) {
	if logType == LogTypeConsume && !common.LogConsumeEnabled {
		return
	}
	username, _ := GetUsernameById(userId, false)
	log := &Log{
		UserId:    userId,
		Username:  username,
		CreatedAt: common.GetTimestamp(),
		Type:      logType,
		Content:   content,
	}
	if logType == LogTypeManage {
		var c *gin.Context
		if len(request) > 0 {
			c = request[0]
		}
		actorRole := 0
		if c != nil {
			actorRole = c.GetInt("role")
		}
		RecordAuditLog(c, AuditLog{UserId: userId, Username: username, ActorRole: actorRole, Category: AuditCategoryOperation, Content: content, Other: AuditOther{AdminInfo: adminInfo, Op: operation}, Success: true})
		return
	}
	if len(request) > 0 && request[0] != nil {
		log.RequestId = request[0].GetString(common.RequestIdKey)
	}
	if adminInfo != nil || operation != nil {
		data, err := common.Marshal(AuditOther{AdminInfo: adminInfo, Op: operation})
		if err != nil {
			common.SysError(common.LogText("failed to encode log admin info: %s", err.Error()))
			return
		}
		log.Other = string(data)
	}
	if err := createLog(log); err != nil {
		common.SysLog(common.LogText("failed to record log: %s", err.Error()))
	}
}

// RecordLoginLog writes new login events to the independent audit table.
// username 由调用方传入（登录流程已持有用户对象），避免额外的数据库查询。
// content 为英文兜底文本（用于导出）；action+params 供前端本地化渲染。
// other 包含 login_method、user_agent 等结构化信息。
func RecordLoginLog(userId, actorRole int, username string, content string, ip string, action string, params map[string]any, other AuditOther, request ...*gin.Context) {
	var c *gin.Context
	if len(request) > 0 {
		c = request[0]
	}
	RecordLoginAudit(c, LoginAuditEntry{UserId: userId, ActorRole: actorRole, Username: username, Ip: ip, Action: action, Content: content, Params: params, Other: other, Success: true})
}

// LoginAuditEntry is one login-category audit row: a sign-in, a sign-up, a
// refused sign-in or a password reset event. UserId is 0 for a row that
// names no account.
type LoginAuditEntry struct {
	UserId, ActorRole int
	Username, Ip      string
	Action, Content   string
	Params            map[string]any
	Other             AuditOther // RootInfo is sent to root viewers only
	Success           bool
}

// RecordLoginAudit writes a login-category row; Success is false for
// refusals. The request fills IP, user agent and request id.
func RecordLoginAudit(c *gin.Context, entry LoginAuditEntry) {
	other := entry.Other
	other.Op = &AuditOperation{Action: entry.Action, Params: entry.Params}
	RecordAuditLog(c, AuditLog{UserId: entry.UserId, Username: entry.Username, ActorRole: entry.ActorRole, Category: AuditCategoryLogin,
		Action: entry.Action, Content: entry.Content, Ip: entry.Ip, Other: other, Success: entry.Success})
}

// RecordOperationAuditLog writes new operation/security events to the audit table.
// logUserId 为日志归属者，管理审计日志应归属实际操作者；目标资源/用户放入
// action params。username 内部按 logUserId 查询。content 为英文兜底文本（供导出使用）。
// action+params 写入 Other.op，供前端本地化渲染（普通用户可见，不含敏感信息）。
// adminInfo 存放操作者身份（写入 Other.admin_info，普通用户查询时剥离）；
// auditInfo 存放路由/方法/结果等中间件兜底信息（写入 Other.audit_info，普通用户查询时剥离）。
func RecordOperationAuditLog(logUserId, actorRole int, content string, ip string, action string, params map[string]any, adminInfo *AuditAdminInfo, auditInfo *AuditRequestInfo, request ...*gin.Context) {
	username, _ := GetUsernameById(logUserId, false)
	other := AuditOther{
		Op:        &AuditOperation{Action: action, Params: params},
		AdminInfo: adminInfo,
		AuditInfo: auditInfo,
	}
	var c *gin.Context
	if len(request) > 0 {
		c = request[0]
	}
	category := AuditCategoryOperation
	if adminInfo == nil {
		category = AuditCategorySecurity
	}
	status, success := 200, true
	if auditInfo != nil {
		status = auditInfo.Status
		success = auditInfo.Success
	}
	RecordAuditLog(c, AuditLog{UserId: logUserId, Username: username, ActorRole: actorRole, Category: category, Action: action, Content: content, Ip: ip, Status: status, Success: success, Other: other})
}

// RecordTopupLog writes a top-up log whose content is the given parts in order.
func RecordTopupLog(userId int, content []*common.Message, callerIp string, paymentMethod string, callbackPaymentMethod string) {
	username, _ := GetUsernameById(userId, false)
	other := NewLogOther()
	other.MergeAdmin(map[string]any{
		"server_ip":               common.GetIp(),
		"node_name":               common.NodeName,
		"caller_ip":               callerIp,
		"payment_method":          paymentMethod,
		"callback_payment_method": callbackPaymentMethod,
		"version":                 common.Version,
	})
	log := &Log{
		UserId:    userId,
		Username:  username,
		CreatedAt: common.GetTimestamp(),
		Type:      LogTypeTopup,
		Content:   other.setContent(content),
		Ip:        callerIp,
		Other:     other.JSONString(),
	}
	err := createLog(log)
	if err != nil {
		common.SysLog(common.LogText("failed to record topup log: %s", err.Error()))
	}
}

// RecordErrorLog stores a failed relay attempt. upstreamRequestId is the
// user-visible upstream request id; the caller leaves it empty when the
// upstream's answer is hidden from the user.
func RecordErrorLog(c *gin.Context, userId int, channelId int, modelName string, tokenName string, content string, upstreamRequestId string, tokenId int, useTimeSeconds int,
	isStream bool, group string, other *LogOther) {
	logger.LogInfo(c, common.LogText("record error log: userId=%d, channelId=%d, modelName=%s, tokenName=%s, content=%s", userId, channelId, modelName, tokenName, common.LocalLogPreview(content)))
	username := c.GetString("username")
	requestId := c.GetString(common.RequestIdKey)
	ip, otherStr := logAddress(c, userId, other)
	log := &Log{
		UserId:            userId,
		Username:          username,
		CreatedAt:         common.GetTimestamp(),
		Type:              LogTypeError,
		Content:           content,
		PromptTokens:      0,
		CompletionTokens:  0,
		TokenName:         tokenName,
		ModelName:         modelName,
		Quota:             0,
		ChannelId:         channelId,
		TokenId:           tokenId,
		UseTime:           useTimeSeconds,
		IsStream:          isStream,
		Group:             group,
		Ip:                ip,
		RequestId:         requestId,
		UpstreamRequestId: upstreamRequestId,
		Other:             otherStr,
	}
	err := createLog(log)
	if err != nil {
		logger.LogError(c, common.LogText("failed to record log: %s", err.Error()))
	}
}

type RecordConsumeLogParams struct {
	ChannelId        int               `json:"channel_id"`
	PromptTokens     int               `json:"prompt_tokens"`
	CompletionTokens int               `json:"completion_tokens"`
	ModelName        string            `json:"model_name"`
	TokenName        string            `json:"token_name"`
	Quota            int               `json:"quota"`
	Content          []*common.Message `json:"content"`
	TokenId          int               `json:"token_id"`
	UseTimeSeconds   int               `json:"use_time_seconds"`
	IsStream         bool              `json:"is_stream"`
	Group            string            `json:"group"`
	Other            *LogOther         `json:"other"`
}

func RecordConsumeLog(c *gin.Context, userId int, params RecordConsumeLogParams) {
	// Request plugin report hooks read what the request settled, whether or
	// not consume logs are kept.
	common.SetContextKey(c, constant.ContextKeyConsumeLog, &params)
	if call, ok := common.GetContextKeyType[*ApiCall](c, constant.ContextKeyApiCall); ok {
		call.charge(params.Quota)
	}
	if !common.LogConsumeEnabled {
		return
	}
	logger.LogInfo(c, common.LogText("record consume log: userId=%d, params=%s", userId, common.GetJsonString(params)))
	username := c.GetString("username")
	requestId := c.GetString(common.RequestIdKey)
	upstreamRequestId := c.GetString(common.UpstreamRequestIdKey)
	createdAt := common.GetTimestamp()
	other := params.Other
	content := other.setContent(params.Content)
	ip, otherStr := logAddress(c, userId, other)
	log := &Log{
		UserId:            userId,
		Username:          username,
		CreatedAt:         createdAt,
		Type:              LogTypeConsume,
		Content:           content,
		PromptTokens:      params.PromptTokens,
		CompletionTokens:  params.CompletionTokens,
		TokenName:         params.TokenName,
		ModelName:         params.ModelName,
		Quota:             params.Quota,
		ChannelId:         params.ChannelId,
		TokenId:           params.TokenId,
		UseTime:           params.UseTimeSeconds,
		IsStream:          params.IsStream,
		Group:             params.Group,
		Ip:                ip,
		RequestId:         requestId,
		UpstreamRequestId: upstreamRequestId,
		Other:             otherStr,
	}
	err := createLog(log)
	if err != nil {
		logger.LogError(c, common.LogText("failed to record log: %s", err.Error()))
	}
	if common.DataExportEnabled {
		var cacheReadTokens, cacheCreationTokens int
		if other != nil {
			cacheReadTokens, _ = other.public["cache_tokens"].(int)
			// The settlement path already normalizes the cache creation total.
			// Do not add the 5m/1h breakdown again or infer tokens from prices.
			cacheCreationTokens, _ = other.public["cache_write_tokens"].(int)
		}
		LogQuotaData(QuotaDataLogParams{
			UserID:              userId,
			Username:            username,
			ModelName:           params.ModelName,
			Quota:               params.Quota,
			CreatedAt:           createdAt,
			TokenUsed:           params.PromptTokens + params.CompletionTokens,
			CacheReadTokens:     int64(cacheReadTokens),
			CacheCreationTokens: int64(cacheCreationTokens),
			UseGroup:            params.Group,
			TokenID:             params.TokenId,
			ChannelID:           params.ChannelId,
			NodeName:            common.NodeName,
		})
	}
}

type RecordTaskBillingLogParams struct {
	UserId    int
	LogType   int
	Content   []*common.Message
	ChannelId int
	ModelName string
	Quota     int
	TokenId   int
	Group     string
	Other     *LogOther
	NodeName  string // 任务发起节点；为空时回退当前节点
}

func RecordTaskBillingLog(params RecordTaskBillingLogParams) {
	if params.LogType == LogTypeConsume && !common.LogConsumeEnabled {
		return
	}
	username, _ := GetUsernameById(params.UserId, false)
	tokenName := ""
	if params.TokenId > 0 {
		if token, err := GetTokenById(params.TokenId); err == nil {
			tokenName = token.Name
		}
	}
	createdAt := common.GetTimestamp()
	other := params.Other
	log := &Log{
		UserId:    params.UserId,
		Username:  username,
		CreatedAt: createdAt,
		Type:      params.LogType,
		Content:   other.setContent(params.Content),
		TokenName: tokenName,
		ModelName: params.ModelName,
		Quota:     params.Quota,
		ChannelId: params.ChannelId,
		TokenId:   params.TokenId,
		Group:     params.Group,
		Other:     other.JSONString(),
	}
	err := createLog(log)
	if err != nil {
		common.SysError(common.LogText("failed to record the billing log of a task (type %d, 6 is a refund): user %d, %d quota, token %d, channel %d, model %s, details %s: %s",
			log.Type, log.UserId, log.Quota, log.TokenId, log.ChannelId, log.ModelName, log.Other, err.Error()))
	}
	if params.LogType == LogTypeConsume && common.DataExportEnabled {
		nodeName := params.NodeName
		if nodeName == "" {
			nodeName = common.NodeName
		}
		LogQuotaData(QuotaDataLogParams{
			UserID:    params.UserId,
			Username:  username,
			ModelName: params.ModelName,
			Quota:     params.Quota,
			CreatedAt: createdAt,
			UseGroup:  params.Group,
			TokenID:   params.TokenId,
			ChannelID: params.ChannelId,
			NodeName:  nodeName,
		})
	}
}

// LogFilter holds usage-log search criteria, shared by the log list and the log
// export. Personal queries scope the logs by user ID before applying these
// filters: Username and Channel are administrator filters. ExcludeTypes removes
// log types whatever Type asks for.
type LogFilter struct {
	Type              int
	ExcludeTypes      []int
	StartTimestamp    int64
	EndTimestamp      int64
	ModelName         string
	Username          string
	TokenName         string
	Channel           int
	Group             string
	RequestId         string
	UpstreamRequestId string
	// Ip is an address as RequestIP returns it, or an IPv6 network as IPNetwork
	// does. Only root may search for it: how many logs match would tell others
	// where a user is.
	Ip string

	// The names ModelName and Username stand for when they are patterns, once
	// they are known (logWalk.findNames).
	modelNames []string
	usernames  []string
}

// OneUser reports whether the filter leaves the logs of exactly one user: it has
// a name and not a pattern.
func (f LogFilter) OneUser() bool {
	return f.Username != "" && !strings.Contains(f.Username, "%")
}

func (f LogFilter) apply(tx *gorm.DB) (*gorm.DB, error) {
	var err error
	if f.Type != LogTypeUnknown {
		tx = tx.Where("logs.type = ?", f.Type)
	}
	if len(f.ExcludeTypes) > 0 {
		tx = tx.Where("logs.type NOT IN ?", f.ExcludeTypes)
	}
	if len(f.modelNames) > 0 {
		tx = tx.Where("logs.model_name IN ?", f.modelNames)
	} else if tx, err = applyExplicitLogTextFilter(tx, "logs.model_name", f.ModelName); err != nil {
		return nil, err
	}
	if len(f.usernames) > 0 {
		tx = tx.Where("logs.username IN ?", f.usernames)
	} else if tx, err = applyExplicitLogTextFilter(tx, "logs.username", f.Username); err != nil {
		return nil, err
	}
	if f.TokenName != "" {
		tx = tx.Where("logs.token_name = ?", f.TokenName)
	}
	if f.RequestId != "" {
		tx = tx.Where("logs.request_id = ?", f.RequestId)
	}
	if f.UpstreamRequestId != "" {
		tx = tx.Where("logs.upstream_request_id = ?", f.UpstreamRequestId)
	}
	if patterns := networkPatterns(f.Ip); len(patterns) > 0 {
		var conditions []string
		var values []any
		for _, pattern := range patterns {
			conditions = append(conditions, "logs.ip LIKE ? AND logs.ip NOT LIKE ?")
			values = append(values, pattern[0], pattern[1])
		}
		tx = tx.Where("("+strings.Join(conditions, " OR ")+")", values...)
	} else if f.Ip != "" {
		tx = tx.Where("logs.ip = ?", f.Ip)
	}
	if f.StartTimestamp != 0 {
		tx = tx.Where("logs.created_at >= ?", f.StartTimestamp)
	}
	if f.EndTimestamp != 0 {
		tx = tx.Where("logs.created_at <= ?", f.EndTimestamp)
	}
	if f.Channel != 0 {
		tx = tx.Where("logs.channel_id = ?", f.Channel)
	}
	if f.Group != "" {
		tx = tx.Where("logs."+logGroupCol+" = ?", f.Group)
	}
	return tx, nil
}

// LogCountCap is the most matching logs the lists of usage and audit logs
// count. Counting every match of a large logs table takes seconds; past the cap
// a list reports the cap and that more logs match, and its pages go on past the
// cap. Tests lower it.
var LogCountCap = 10000

// selectLogs selects the logs of a user that filter matches, or with userId 0
// those of all users.
func selectLogs(tx *gorm.DB, userId int, filter LogFilter) (*gorm.DB, error) {
	if userId > 0 {
		filter.Username = ""
		tx = tx.Where("logs.user_id = ?", userId)
	}
	return filter.apply(tx)
}

// countUpToCap counts the usage or audit logs tx matches, reading at most
// LogCountCap+1 of them. capped reports that more than LogCountCap match; total
// is then LogCountCap. hint is an optimizer hint for the query of the logs.
func countUpToCap(tx *gorm.DB, hint string) (total int64, capped bool, err error) {
	if total, err = countLogs(tx, hint, LogCountCap+1); err != nil {
		return 0, false, err
	}
	if total > int64(LogCountCap) {
		return int64(LogCountCap), true, nil
	}
	return total, false, nil
}

// countLogs counts at most limit of the logs tx matches.
func countLogs(tx *gorm.DB, hint string, limit int) (total int64, err error) {
	// A LIMIT on the count itself applies to its one result row, so the limit
	// goes on the rows being counted: SELECT count(*) FROM (SELECT 1 FROM logs
	// WHERE … LIMIT cap+1) AS matching_logs.
	column := "1"
	if hint != "" {
		column = "/*+ " + hint + " */ 1"
	}
	matching := tx.Session(&gorm.Session{}).Select(column).Limit(limit)
	db := LOG_DB.WithContext(tx.Statement.Context)
	err = db.Table("(?) AS matching_logs", matching).Select(logPageColumns(db, "count(*)", "")).Scan(&total).Error
	return total, err
}

// boundLogPage keeps a log page bounded whatever the caller passes: a page
// size below 1 is the default size, and an offset below 0 starts at the first
// log. gorm writes no LIMIT for a negative size, so the page would be every
// matching log.
func boundLogPage(startIdx int, num int) (int, int) {
	if num < 1 {
		num = common.ItemsPerPage
	}
	return max(startIdx, 0), num
}

// newestLogsFirst is the order of the usage logs in lists and exports.
func newestLogsFirst() string {
	if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		return clickHouseLogOrder("logs.")
	}
	return "logs.created_at DESC, logs.id DESC"
}

// findLogPage returns num of the logs tx matches after the first startIdx, in
// order. With indexes (LogFilter.pageIndex) it finds their ids in one of them
// first, and only then reads the rows.
//
// Without one it reads the rows directly. Asked for their ids only, MySQL 8.0
// walks idx_created_at_id from the newest log of all, not from the end of the
// period or the last log of an export: it plans for another index that has the
// ids, and forgets the period when it changes to this one for the order.
func findLogPage(tx *gorm.DB, index string, order string, startIdx int, num int) (logs []*Log, err error) {
	tx = tx.Session(&gorm.Session{})
	if index == "" || common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		err = tx.Select(logPageColumns(tx, "logs.*", "")).Order(order).Limit(num).Offset(startIdx).Find(&logs).Error
		return logs, err
	}
	column := "logs.id"
	if hint := logIndexHint(index); hint != "" {
		// It does not always choose the index by itself.
		column = "/*+ " + hint + " */ " + column
	}
	found := tx.Model(&Log{}).Select(column).Order(order).Limit(num).Offset(startIdx)
	err = LOG_DB.WithContext(tx.Statement.Context).Table("(?) AS found", found).
		Select(logPageColumns(tx, "logs.*", "")).
		Joins("JOIN logs ON logs.id = found.id").
		Order(order).Find(&logs).Error
	return logs, err
}

// GetAllLogs returns a page of the logs matching filter, newest first, and
// their count up to LogCountCap; totalCapped reports that more match.
func GetAllLogs(filter LogFilter, startIdx int, num int) (logs []*Log, total int64, totalCapped bool, err error) {
	startIdx, num = boundLogPage(startIdx, num)
	userId, err := logUserId(filter.Username)
	if err != nil {
		return nil, 0, false, err
	}
	db, cancel := logPageDB()
	defer cancel()
	tx, err := selectLogs(db, userId, filter)
	if err != nil {
		return nil, 0, false, err
	}
	total, totalCapped, err = countUpToCap(tx.Model(&Log{}), logIndexHint(filter.pageIndex(userId)))
	if err != nil {
		return nil, 0, false, logPageError(err, err)
	}
	if !totalCapped && int64(startIdx) >= total {
		return []*Log{}, total, false, nil
	}
	logs, err = findLogPage(tx, filter.pageIndex(userId), newestLogsFirst(), startIdx, num)
	if err != nil {
		return nil, 0, false, logPageError(err, err)
	}
	if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		assignDisplayLogIds(logs, startIdx)
	}

	return logs, total, totalCapped, fillChannelNames(logs)
}

// fillChannelNames sets the present name of the channel of each log.
func fillChannelNames(logs []*Log) error {
	channelIds := types.NewSet[int]()
	for _, log := range logs {
		if log.ChannelId != 0 {
			channelIds.Add(log.ChannelId)
		}
	}

	if channelIds.Len() > 0 {
		var channels []struct {
			Id   int    `gorm:"column:id"`
			Name string `gorm:"column:name"`
		}
		if common.MemoryCacheEnabled {
			// Cache get channel
			for _, channelId := range channelIds.Items() {
				if cacheChannel, err := CacheGetChannel(channelId); err == nil {
					channels = append(channels, struct {
						Id   int    `gorm:"column:id"`
						Name string `gorm:"column:name"`
					}{
						Id:   channelId,
						Name: cacheChannel.Name,
					})
				}
			}
		} else {
			// Bulk query channels from DB
			if err := DB.Table("channels").Select("id, name").Where("id IN ?", channelIds.Items()).Find(&channels).Error; err != nil {
				return err
			}
		}
		channelMap := make(map[int]string, len(channels))
		for _, channel := range channels {
			channelMap[channel.Id] = channel.Name
		}
		for i := range logs {
			logs[i].ChannelName = channelMap[logs[i].ChannelId]
		}
	}

	return nil
}

// GetUserLogs is GetAllLogs for one user's own logs, shaped for that user.
func GetUserLogs(userId int, filter LogFilter, startIdx int, num int) (logs []*Log, total int64, totalCapped bool, err error) {
	startIdx, num = boundLogPage(startIdx, num)
	db, cancel := logPageDB()
	defer cancel()
	tx, err := filter.apply(db.Where("logs.user_id = ?", userId))
	if err != nil {
		return nil, 0, false, err
	}
	total, totalCapped, err = countUpToCap(tx.Model(&Log{}), logIndexHint(filter.pageIndex(userId)))
	if err != nil {
		common.SysError(common.LogText("failed to count user logs: %s", err.Error()))
		return nil, 0, false, logPageError(err, common.NewMessage("Failed to query logs"))
	}
	if !totalCapped && int64(startIdx) >= total {
		return []*Log{}, total, false, nil
	}
	logs, err = findLogPage(tx, filter.pageIndex(userId), newestLogsFirst(), startIdx, num)
	if err != nil {
		common.SysError(common.LogText("failed to search user logs: %s", err.Error()))
		return nil, 0, false, logPageError(err, common.NewMessage("Failed to query logs"))
	}

	formatUserLogs(logs, startIdx)
	return logs, total, totalCapped, err
}

// StreamAllLogs calls fn with each log matching filter, newest first. format is
// what shapes the lists of the reader (AdminLogFormat or FormatRootLogs). An
// export never holds the whole result in memory (streamLogs).
func StreamAllLogs(ctx context.Context, filter LogFilter, format func([]*Log), fn func(*Log) error) error {
	userId, err := logUserId(filter.Username)
	if err != nil {
		return err
	}
	channelNames := make(map[int]string)
	return streamLogs(ctx, userId, filter, func(log *Log) error {
		if log.ChannelId != 0 {
			name, ok := channelNames[log.ChannelId]
			if !ok {
				if channel, err := CacheGetChannel(log.ChannelId); err == nil {
					name = channel.Name
				}
				channelNames[log.ChannelId] = name
			}
			log.ChannelName = name
		}
		format([]*Log{log})
		return fn(log)
	})
}

// StreamUserLogs is StreamAllLogs for one user's own logs, shaped like the
// user log list.
func StreamUserLogs(ctx context.Context, userId int, filter LogFilter, fn func(*Log) error) error {
	if userId <= 0 {
		return errors.New("no user to export the logs of")
	}
	count := 0
	return streamLogs(ctx, userId, filter, func(log *Log) error {
		count++
		log.Id = count
		log.ChannelName = ""
		log.format(logOtherVisibilityUser, false)
		return fn(log)
	})
}

// logExportPage is how many logs an export reads at a time. Tests lower it.
var logExportPage = 1000

// nextLogsToExport reads the logExportPage logs that follow last, or the first
// ones without it, in order. userId 0 takes every user.
func nextLogsToExport(ctx context.Context, userId int, filter LogFilter, last *Log, order string) ([]*Log, error) {
	ctx, cancel := context.WithTimeout(ctx, logPageTimeout+time.Second)
	defer cancel()
	if last != nil {
		filter.EndTimestamp = last.CreatedAt
	}
	tx, err := selectLogs(LOG_DB.WithContext(ctx), userId, filter)
	if err != nil {
		return nil, err
	}
	if last != nil {
		tx = tx.Where("(logs.created_at < ? OR (logs.created_at = ? AND logs.id < ?))", last.CreatedAt, last.CreatedAt, last.Id)
	}
	logs, err := findLogPage(tx, filter.pageIndex(userId), order, 0, logExportPage)
	return logs, logPageError(err, err)
}

// streamLogs calls fn with each log of the user that filter matches, or with
// userId 0 of all users. It reads logExportPage logs at a time, so that no query
// lasts longer than those of the log pages.
func streamLogs(ctx context.Context, userId int, filter LogFilter, fn func(*Log) error) error {
	// ClickHouse does not find a page by its first log quickly. SQLite would
	// sort all logs of the user, model or channel again for each page.
	if common.UsingLogDatabase(common.DatabaseTypeClickHouse) || common.UsingLogDatabase(common.DatabaseTypeSQLite) {
		return streamLogsAtOnce(ctx, userId, filter, fn)
	}
	var last *Log
	for {
		logs, err := nextLogsToExport(ctx, userId, filter, last, newestLogsFirst())
		if errors.Is(err, ErrLogSearchTooLong) {
			// The next logs may be far away, those of a channel that was not
			// used for weeks for example, and the database expects them near.
			// It cannot go through the logs of all others in this order.
			logs, err = nextLogsToExport(ctx, userId, filter, last, "logs.created_at + 0 DESC, logs.id DESC")
		}
		if err != nil {
			return err
		}
		if len(logs) > 0 {
			// fn may change the log.
			last = &Log{Id: logs[len(logs)-1].Id, CreatedAt: logs[len(logs)-1].CreatedAt}
		}
		for _, log := range logs {
			if err := fn(log); err != nil {
				return err
			}
		}
		if len(logs) < logExportPage {
			return nil
		}
	}
}

// streamLogsAtOnce is streamLogs with one query.
func streamLogsAtOnce(ctx context.Context, userId int, filter LogFilter, fn func(*Log) error) error {
	tx, err := selectLogs(LOG_DB.WithContext(ctx), userId, filter)
	if err != nil {
		return err
	}
	rows, err := tx.Model(&Log{}).Order(newestLogsFirst()).Rows()
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var log Log
		if err := LOG_DB.ScanRows(rows, &log); err != nil {
			return err
		}
		if err := fn(&log); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return reportDirectDatabaseError(tx, err)
	}
	return nil
}

type Stat struct {
	Quota int `json:"quota"`
	Rpm   int `json:"rpm"`
	Tpm   int `json:"tpm"`
}

// SumUsedQuota sums the consumption the filters match and the requests and
// tokens of the last minute. userId 0 takes every user.
func SumUsedQuota(userId int, filter LogFilter) (stat Stat, err error) {
	filter.Type = LogTypeUnknown // only consumption counts, whatever the list shows
	if userId == 0 {
		if userId, err = logUserId(filter.Username); err != nil {
			return stat, err
		}
	}
	db, cancel := logPageDB()
	defer cancel()
	// 执行查询
	quota, err := sumQuota(db, userId, filter, filter.pageIndex(userId))
	if err != nil {
		common.SysError(common.LogText("failed to query log stat: %s", err.Error()))
		return stat, logPageError(err, common.NewMessage("Failed to query statistics"))
	}
	if stat, err = logRates(db, userId, filter); err != nil {
		return stat, err
	}
	stat.Quota = int(quota)
	return stat, nil
}

// SumLogRates returns the requests and tokens of the last minute that the
// filter matches, without the quota.
func SumLogRates(ctx context.Context, search LogSearch) (stat Stat, err error) {
	userId, err := search.owner()
	if err != nil {
		return stat, err
	}
	walk := newLogWalk(ctx, userId, search.Filter, logPosition{}, time.Time{})
	db, _, cancel := walk.database(logSearchTime)
	defer cancel()
	return logRates(db, userId, search.Filter)
}

func logRates(db *gorm.DB, userId int, filter LogFilter) (stat Stat, err error) {
	// 只统计最近60秒的rpm和tpm
	filter.Type, filter.ExcludeTypes = LogTypeConsume, nil
	filter.StartTimestamp, filter.EndTimestamp = time.Now().Add(-60*time.Second).Unix(), 0
	tx, err := selectLogs(db.Table("logs"), userId, filter)
	if err != nil {
		return stat, err
	}
	hint := ""
	if userId != 0 {
		hint = logIndexHint(filter.pageIndex(userId))
	}
	err = tx.Select(logPageColumns(db, "count(*) rpm, COALESCE(sum(prompt_tokens), 0) + COALESCE(sum(completion_tokens), 0) tpm", hint)).Scan(&stat).Error
	if err != nil {
		common.SysError(common.LogText("failed to query rpm/tpm stat: %s", err.Error()))
		return stat, logPageError(err, common.NewMessage("Failed to query statistics"))
	}
	return stat, nil
}

func SumUsedToken(logType int, startTimestamp int64, endTimestamp int64, modelName string, username string, tokenName string) (token int) {
	tx := LOG_DB.Table("logs").Select("COALESCE(sum(prompt_tokens), 0) + COALESCE(sum(completion_tokens), 0)")
	if username != "" {
		tx = tx.Where("username = ?", username)
	}
	if tokenName != "" {
		tx = tx.Where("token_name = ?", tokenName)
	}
	if startTimestamp != 0 {
		tx = tx.Where("created_at >= ?", startTimestamp)
	}
	if endTimestamp != 0 {
		tx = tx.Where("created_at <= ?", endTimestamp)
	}
	if modelName != "" {
		tx = tx.Where("model_name = ?", modelName)
	}
	tx.Where("type = ?", LogTypeConsume).Scan(&token)
	return token
}

func CountOldLog(ctx context.Context, targetTimestamp int64) (int64, error) {
	var total int64
	if err := LOG_DB.WithContext(ctx).Model(&Log{}).Where("created_at < ?", targetTimestamp).Count(&total).Error; err != nil {
		return 0, err
	}
	return total, nil
}

// DeleteOldLogBatch deletes up to limit logs from before targetTimestamp in one
// statement of its own. Repeating it after an unclear error does no harm, but
// then nobody has counted what the first one deleted.
func DeleteOldLogBatch(ctx context.Context, targetTimestamp int64, limit int) (int64, error) {
	if limit <= 0 {
		limit = 100
	}
	if nil != ctx.Err() {
		return 0, ctx.Err()
	}

	if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		// ClickHouse DELETE is a heavy mutation that rewrites data parts, so
		// per-batch mutations would be pathologically slow. Remove all matching
		// rows in a single synchronous mutation regardless of limit; the reported
		// count lets the caller's progress loop complete in one pass.
		total, err := CountOldLog(ctx, targetTimestamp)
		if err != nil {
			return 0, err
		}
		if total == 0 {
			return 0, nil
		}
		if err := LOG_DB.WithContext(ctx).Exec(
			"ALTER TABLE logs DELETE WHERE created_at < ? SETTINGS mutations_sync = 1",
			targetTimestamp,
		).Error; err != nil {
			return 0, err
		}
		return total, nil
	}

	db := LOG_DB.WithContext(ctx).Session(&gorm.Session{SkipDefaultTransaction: true})
	old := db.Where("created_at < ?", targetTimestamp).Limit(limit)
	if !common.UsingLogDatabase(common.DatabaseTypeMySQL) {
		// Only MySQL has DELETE with LIMIT; the others would delete all at once.
		old = db.Where("id IN (?)", old.Model(&Log{}).Select("id"))
	}
	result := old.Delete(&Log{})
	if nil != result.Error {
		return 0, result.Error
	}
	return result.RowsAffected, nil
}
