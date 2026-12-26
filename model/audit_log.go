package model

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const (
	AuditCategoryLogin       = "login"
	AuditCategorySecurity    = "security"
	AuditCategoryOperation   = "operation"
	AuditCategoryAccessToken = "access_token"
)

// AuditLog is retained independently of usage logs and their cleanup/TTL policy.
// TokenRef identifies a PAT generation without storing its bearer credential.
type AuditLog struct {
	Id         int        `json:"id"`
	EventId    string     `json:"event_id" gorm:"type:varchar(64);uniqueIndex;index:idx_audit_time_event,priority:2"`
	UserId     int        `json:"user_id" gorm:"index:idx_audit_user_time,priority:1"`
	Username   string     `json:"username" gorm:"type:varchar(64);index"`
	ActorRole  int        `json:"actor_role"` // Immutable role of the actor when the event began, not the log owner.
	CreatedAt  int64      `json:"created_at" gorm:"type:bigint;index:idx_audit_user_time,priority:2;index:idx_audit_token_time,priority:2;index;index:idx_audit_time_event,priority:1"`
	Category   string     `json:"category" gorm:"type:varchar(24);index"`
	Action     string     `json:"action" gorm:"type:varchar(128)"`
	TokenRef   string     `json:"token_ref" gorm:"type:varchar(64);index:idx_audit_token_time,priority:1"`
	AuthMethod string     `json:"auth_method" gorm:"type:varchar(24)"`
	Ip         string     `json:"ip" gorm:"type:varchar(64)"`
	UserAgent  string     `json:"user_agent" gorm:"type:varchar(512)"`
	Method     string     `json:"method" gorm:"type:varchar(16)"`
	Route      string     `json:"route" gorm:"type:varchar(255)"`
	Status     int        `json:"status"`
	Success    bool       `json:"success"`
	RequestId  string     `json:"request_id" gorm:"type:varchar(64);index"`
	Content    string     `json:"content" gorm:"type:text"`
	Other      AuditOther `json:"other" gorm:"type:json"`
}

// FailedUserQuotaAdjustmentContent is the content of the audit row of a failed
// administrator quota adjustment.
const FailedUserQuotaAdjustmentContent = "Failed user quota adjustment"

// Audit rows about recharges, hidden from viewers without billing:read:
// administrator quota adjustments and order completion, redemption code and
// subscription management (by action, and by route for generic, empty-action
// and access token rows), payment routes, and failed quota adjustments.
var (
	rechargeAuditActions        = []string{"user.quota_add", "user.quota_subtract", "user.quota_override", "user.topup_complete"}
	rechargeAuditActionPrefixes = []string{"redemption.%", "subscription.%"}
	rechargeAuditRoutePrefixes  = []string{"/api/redemption%", "/api/subscription/%", "/api/user/topup%"}
	rechargeAuditRoutes         = []string{
		"/api/user/pay", "/api/user/amount", "/api/user/stripe/pay", "/api/user/stripe/amount", "/api/user/creem/pay",
		"/api/user/waffo/amount", "/api/user/waffo/pay", "/api/user/waffo-pancake/amount", "/api/user/waffo-pancake/pay",
	}
)

// Audit rows about redemption codes are hidden from viewers without
// redemption:read; rows about the payment gateway (its routes, and the
// option.update rows naming one of its keys, whose content holds the key name
// only) from viewers without payment_gateway:read.
const (
	redemptionAuditActionPrefix    = "redemption.%"
	redemptionAuditRoutePrefix     = "/api/redemption%"
	paymentGatewayAuditRoutePrefix = "/api/option/waffo-pancake%"
	paymentGatewayAuditRoute       = "/api/option/payment_compliance"
	optionUpdateAuditContent       = "Updated system setting "
)

type AuditLogFilter struct {
	SelfView              bool // Server-selected: the viewer's own events, without administrator metadata and without the reason of an automatic invite abuse ban, whatever the viewer's role.
	ExcludeRecharge       bool // Server-selected: the viewer may not see recharge rows.
	ExcludeRedemption     bool // Server-selected: the viewer may not see redemption code rows.
	ExcludePaymentGateway bool // Server-selected: the viewer may not see payment gateway rows.
	UpstreamDiagnostics   bool // Server-selected: an admin viewer holding ops:read also sees root_info.
	UserId                int
	Username              string
	Category              string
	TokenRef              string
	ExcludeTokenRef       string
	RequestId             string
	StartTimestamp        int64
	EndTimestamp          int64
	Success               *bool
	Action                string // exact action
	Ip                    string // exact client IP
	Email                 string // normalised address: the password reset events about it
}

// The contents of the password reset rows (the actions the email filter
// finds) are one of these texts, the normalised address, then ": " and the
// outcome or reason (nothing after the address for user.password_reset);
// controller/audit.go builds them from these. The filter matches the start
// of the content, so text inside a crafted address cannot make a row match
// another address.
const (
	PasswordResetRequestContent = "Password reset email request for "
	PasswordResetContent        = "Reset the password through the email link for "
	PasswordResetFailedContent  = "Password reset through the email link failed for "
)

func AccessTokenFingerprint(token string) string {
	// PostgreSQL returns CHAR(32) tokens padded with spaces. Normalize that
	// storage padding so persisted tokens and incoming credentials share a ref.
	token = strings.TrimRight(token, " ")
	if token == "" {
		return ""
	}
	digest := sha256.Sum256([]byte(token))
	return fmt.Sprintf("%x", digest)
}

// RecordAuditLog captures safe request metadata only; raw URLs, query strings,
// credentials and response/request bodies must never enter this table.
func RecordAuditLog(c *gin.Context, entry AuditLog) {
	ctx := completeAuditLog(c, &entry)
	if entry.Username == "" && entry.UserId > 0 {
		entry.Username, _ = GetUsernameById(entry.UserId, false)
	}
	if LOG_DB == nil {
		logger.LogError(ctx, common.LogText("audit log write failed (request_id=%s): log database unavailable", entry.RequestId))
		return
	}
	db := LOG_DB
	var row any = &entry
	if !common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		// The request waits for this row, and what it records is done. The
		// driver of ClickHouse has a limit of its own.
		limited, cancel := context.WithTimeout(context.Background(), saveAnswerLimit)
		defer cancel()
		db = autocommit(db.WithContext(limited))
	} else {
		encoded, err := common.Marshal(entry.Other)
		if err != nil {
			logger.LogError(ctx, common.LogText("audit log write failed (request_id=%s): %v", entry.RequestId, err))
			return
		}
		// The ClickHouse GORM insert callback passes structs to the native
		// driver without resolving their Valuer. Bind this column's JSON
		// encoding while retaining AuditOther in the domain and API models.
		row = &struct {
			AuditLog     `gorm:"embedded"`
			EncodedOther string `gorm:"column:other;type:json"`
		}{AuditLog: entry, EncodedOther: string(encoded)}
	}
	if err := db.Table("audit_logs").Create(row).Error; err != nil {
		logger.LogError(ctx, common.LogText("audit log write failed (request_id=%s): %v", entry.RequestId, err))
	}
}

// completeAuditLog fills in what the request and the time tell about entry and
// returns the context to log with.
func completeAuditLog(c *gin.Context, entry *AuditLog) context.Context {
	ctx := context.Background()
	if c != nil && c.Request != nil {
		ctx = c.Request.Context()
		entry.RequestId = c.GetString(common.RequestIdKey)
		entry.Ip = c.ClientIP()
		entry.UserAgent = c.Request.UserAgent()
		entry.Method = c.Request.Method
		entry.Route = c.FullPath()
		if entry.Status == 0 {
			entry.Status = c.Writer.Status()
		}
		if entry.AuthMethod == "" {
			entry.AuthMethod = "session"
			if c.GetBool("use_access_token") {
				entry.AuthMethod = "access_token"
			}
		}
	}
	if entry.CreatedAt == 0 {
		entry.CreatedAt = common.GetTimestamp()
	}
	if entry.RequestId == "" {
		entry.RequestId = common.NewRequestId()
	}
	if entry.EventId == "" {
		entry.EventId = common.NewRequestId()
	}
	switch entry.ActorRole {
	case common.RoleCommonUser, common.RoleAdminUser, common.RoleRootUser:
	default:
		logger.LogError(ctx, common.LogText("audit actor role unavailable (request_id=%s, actor_role=%d)", entry.RequestId, entry.ActorRole))
		entry.ActorRole = 0 // Unknown actors remain visible to root only.
	}
	ua := []rune(entry.UserAgent)
	if len(ua) > 512 {
		entry.UserAgent = string(ua[:512])
	}
	return ctx
}

const auditLogBatchSize = 500

// RecordAuditLogForUsers records entry once for each of the users, many in one
// statement: an action on all subscribers of a plan would otherwise keep its
// request waiting for several round trips per user. Users whose rows could not
// be written are named in the server log.
func RecordAuditLogForUsers(c *gin.Context, userIds []int, entry AuditLog) {
	if LOG_DB == nil || common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		for _, userId := range userIds {
			entry.UserId = userId
			RecordAuditLog(c, entry)
		}
		return
	}
	ctx := completeAuditLog(c, &entry)
	for len(userIds) > 0 {
		batch := userIds[:min(auditLogBatchSize, len(userIds))]
		var users []User
		err := DB.Select("id", "username").Where("id IN ?", batch).Find(&users).Error
		if err == nil {
			names := make(map[int]string, len(users))
			for i := range users {
				names[users[i].Id] = users[i].Username
			}
			rows := make([]AuditLog, len(batch))
			for i, userId := range batch {
				rows[i] = entry
				rows[i].UserId, rows[i].Username, rows[i].EventId = userId, names[userId], common.NewRequestId()
			}
			limited, cancel := context.WithTimeout(context.Background(), saveAnswerLimit)
			err = autocommit(LOG_DB.WithContext(limited)).Table("audit_logs").Create(&rows).Error
			cancel()
		}
		if err != nil {
			unwritten := batch
			if databaseUnreachable(err) {
				unwritten = userIds // each further batch could wait as long
			}
			logger.LogError(ctx, common.LogText("audit log write failed (request_id=%s) for users %v: %v", entry.RequestId, unwritten, err))
			if databaseUnreachable(err) {
				return
			}
		}
		userIds = userIds[len(batch):]
	}
}

// GetAuditLogs returns a page of the audit rows matching filter, newest first,
// and their count up to LogCountCap; totalCapped reports that more match. Like
// the log pages it ends with ErrLogSearchTooLong after logPageTimeout.
func GetAuditLogs(filter AuditLogFilter, start, limit, viewerRole int) (logs []*AuditLog, total int64, totalCapped bool, err error) {
	db, cancel := logPageDB()
	defer cancel()
	query := db.Model(&AuditLog{})
	if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		// Decode native JSON through database/sql as text for AuditOther.Scan.
		// Preserve numeric metadata instead of returning quoted Int64 values.
		query = query.WithContext(clickhouse.Context(query.Statement.Context, clickhouse.WithSettings(clickhouse.Settings{
			"output_format_native_write_json_as_string": 1,
			"output_format_json_quote_64bit_integers":   0,
		})))
	}
	if viewerRole < common.RoleRootUser {
		query = query.Where("actor_role IN ?", []int{common.RoleCommonUser, common.RoleAdminUser})
	}
	if filter.SelfView {
		query = query.Where("action <> ?", inviteAbuseAuditAction)
	}
	if filter.ExcludeRecharge {
		query = query.Where("NOT (action IN ? OR action LIKE ? OR action LIKE ? OR route LIKE ? OR route LIKE ? OR route LIKE ? OR route IN ? OR content = ?)",
			rechargeAuditActions, rechargeAuditActionPrefixes[0], rechargeAuditActionPrefixes[1],
			rechargeAuditRoutePrefixes[0], rechargeAuditRoutePrefixes[1], rechargeAuditRoutePrefixes[2],
			rechargeAuditRoutes, FailedUserQuotaAdjustmentContent)
	}
	if filter.ExcludeRedemption {
		query = query.Where("NOT (action LIKE ? OR route LIKE ?)", redemptionAuditActionPrefix, redemptionAuditRoutePrefix)
	}
	if filter.ExcludePaymentGateway {
		condition := "route LIKE ? OR route = ? OR (action = ? AND (content IN ?"
		args := []any{paymentGatewayAuditRoutePrefix, paymentGatewayAuditRoute, "option.update"}
		contents := make([]string, 0, len(paymentGatewayOptionKeys))
		for _, key := range paymentGatewayOptionKeys {
			contents = append(contents, optionUpdateAuditContent+key)
		}
		args = append(args, contents)
		for _, prefix := range paymentGatewayOptionKeyPrefixes {
			condition += " OR content LIKE ?"
			args = append(args, optionUpdateAuditContent+prefix+"%")
		}
		query = query.Where("NOT ("+condition+")))", args...)
	}
	if filter.UserId > 0 {
		query = query.Where("user_id = ?", filter.UserId)
	}
	if filter.Username != "" {
		query = query.Where("username = ?", filter.Username)
	}
	if filter.Category != "" {
		query = query.Where("category = ?", filter.Category)
	}
	if filter.TokenRef != "" {
		query = query.Where("token_ref = ?", filter.TokenRef)
	}
	if filter.ExcludeTokenRef != "" {
		query = query.Where("token_ref <> ?", filter.ExcludeTokenRef)
	}
	if filter.RequestId != "" {
		query = query.Where("request_id = ?", filter.RequestId)
	}
	if filter.StartTimestamp > 0 {
		query = query.Where("created_at >= ?", filter.StartTimestamp)
	}
	if filter.EndTimestamp > 0 {
		query = query.Where("created_at <= ?", filter.EndTimestamp)
	}
	if filter.Success != nil {
		query = query.Where("success = ?", *filter.Success)
	}
	if filter.Action != "" {
		query = query.Where("action = ?", filter.Action)
	}
	if filter.Ip != "" {
		query = query.Where("ip = ?", filter.Ip)
	}
	if filter.Email != "" {
		like, escaped := "content LIKE ? ESCAPE '!'", escapeLikeLiteral(filter.Email, "!")
		if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
			like, escaped = "content LIKE ?", escapeLikeLiteral(filter.Email, `\`)
		}
		query = query.Where("((action = ? AND "+like+") OR (action = ? AND content = ?) OR (action = ? AND "+like+"))",
			"user.password_reset_request", PasswordResetRequestContent+escaped+": %",
			"user.password_reset", PasswordResetContent+filter.Email,
			"user.password_reset_failed", PasswordResetFailedContent+escaped+": %")
	}
	total, totalCapped, err = countUpToCap(query, "")
	if err != nil {
		return nil, 0, false, logPageError(err, err)
	}
	logs = make([]*AuditLog, 0)
	if !totalCapped && int64(start) >= total {
		return logs, total, false, nil
	}
	err = query.Select(logPageColumns(query, "*", "")).Order("created_at DESC").Order("event_id DESC").Offset(start).Limit(limit).Find(&logs).Error
	if err != nil {
		return nil, 0, false, logPageError(err, err)
	}
	visibility := logOtherVisibilityUser
	if !filter.SelfView && (viewerRole >= common.RoleRootUser || (viewerRole >= common.RoleAdminUser && filter.UpstreamDiagnostics)) {
		visibility = logOtherVisibilityRoot
	} else if !filter.SelfView && viewerRole >= common.RoleAdminUser {
		visibility = logOtherVisibilityAdmin
	}
	for _, entry := range logs {
		if visibility != logOtherVisibilityRoot {
			entry.Other.RootInfo = nil
		}
		if visibility == logOtherVisibilityUser {
			entry.Other.AdminInfo = nil
			entry.Other.AuditInfo = nil
		}
	}
	return logs, total, totalCapped, nil
}

// UserAccessTokenStatus describes the legacy users.access_token credential.
//
// Deprecated: 旧版面板访问令牌，仅在升级后的过渡期内使用；删除 users.access_token 列时一并移除。
type UserAccessTokenStatus struct {
	Exists     bool   `json:"exists"`
	TokenHint  string `json:"token_hint"`
	TokenRef   string `json:"token_ref"`
	CreatedAt  *int64 `json:"created_at"`
	LastUsedAt *int64 `json:"last_used_at"`
	LastUsedIp string `json:"last_used_ip"`
}

// GetUserAccessTokenStatus reads last use of the legacy token from the access audit.
//
// Deprecated: 旧版面板访问令牌，仅在升级后的过渡期内使用；删除 users.access_token 列时一并移除。
func GetUserAccessTokenStatus(userId int) (*UserAccessTokenStatus, error) {
	var user User
	if err := DB.Select("id", "role", "access_token", "access_token_created_at").First(&user, userId).Error; err != nil {
		return nil, err
	}
	status := &UserAccessTokenStatus{Exists: user.GetAccessToken() != ""}
	if !status.Exists {
		return status, nil
	}
	status.TokenRef = AccessTokenFingerprint(user.GetAccessToken())
	status.TokenHint = AccessTokenHint(user.GetAccessToken())
	status.CreatedAt = user.AccessTokenCreatedAt
	var latest AuditLog
	query := LOG_DB.Select("created_at", "ip").Where("user_id = ? AND token_ref = ? AND category = ?", userId, status.TokenRef, AuditCategoryAccessToken)
	if user.Role < common.RoleRootUser {
		query = query.Where("actor_role IN ?", []int{common.RoleCommonUser, common.RoleAdminUser})
	}
	err := query.Order("created_at DESC").Order("event_id DESC").Take(&latest).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return status, nil
	}
	if err != nil {
		return nil, err
	}
	status.LastUsedAt = &latest.CreatedAt
	status.LastUsedIp = latest.Ip
	return status, nil
}

// MigrateAuditLogs also supports independently configured ClickHouse log stores.
// No TTL clause or usage-log cleanup integration is intentional.
func MigrateAuditLogs() error {
	if !common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		return LOG_DB.AutoMigrate(&AuditLog{})
	}
	return LOG_DB.Exec(`CREATE TABLE IF NOT EXISTS audit_logs (
		id Int64 DEFAULT 0, event_id String, user_id Int64, username String, actor_role Int32,
		created_at Int64, category String, action String, token_ref String,
		auth_method String, ip String, user_agent String, method String, route String,
		status Int32, success UInt8, request_id String, content String, other JSON
	) ENGINE = MergeTree()
	PARTITION BY toYYYYMM(toDateTime(created_at))
	ORDER BY (created_at, event_id)`).Error
}

func ValidAuditCategory(category string) bool {
	return category == "" || category == AuditCategoryLogin || category == AuditCategorySecurity || category == AuditCategoryOperation || category == AuditCategoryAccessToken
}

// ValidAuditAction accepts an audit action filter: 1 to 128 characters of
// lower-case letters, digits, '_', '.' and ':'.
func ValidAuditAction(action string) bool {
	if action == "" || len(action) > 128 {
		return false
	}
	return strings.Trim(action, "abcdefghijklmnopqrstuvwxyz0123456789_.:") == ""
}

// ValidAuditIP accepts an IP address filter.
func ValidAuditIP(ip string) bool {
	return len(ip) <= 64 && net.ParseIP(ip) != nil
}

// escapeLikeLiteral escapes value for a LIKE pattern with the given escape
// character, so it matches only itself.
func escapeLikeLiteral(value string, escape string) string {
	return strings.NewReplacer(escape, escape+escape, "%", escape+"%", "_", escape+"_").Replace(value)
}

func ValidTokenFingerprint(value string) bool {
	if value == "" {
		return true
	}
	if len(value) != 64 {
		return false
	}
	return strings.Trim(value, "0123456789abcdef") == ""
}
