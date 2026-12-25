package model

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"gorm.io/gorm"
)

const (
	EmptyRefundStatusGranted = "granted"
	// EmptyRefundStatusRevoked: taken back by an administrator, or a code the
	// old refund site revoked. Its requests stay refunded: nobody can claim
	// them again.
	EmptyRefundStatusRevoked = "revoked"

	// emptyRefundBatchSize is how many requests one query looks up or writes.
	emptyRefundBatchSize = 2000
	// emptyRefundItemLimit is how many requests the page lists.
	emptyRefundItemLimit = 500
	// emptyRefundLogDelay: requests of the last seconds wait for the next
	// search. Their logs may still be on the way from a node whose clock is
	// behind, and would change the sum the user confirms.
	emptyRefundLogDelay = 10
	// emptyRefundClockSkew bounds clock differences between nodes and the time
	// between a search and its refund, in seconds.
	emptyRefundClockSkew = 60 * 60
)

// One search stops at emptyRefundScanLimit refundable requests, or after
// looking at emptyRefundReadLimit requests without output, oldest first.
// Variables for the tests only.
var (
	emptyRefundScanLimit = 10_000
	emptyRefundReadLimit = 200_000
	emptyRefundPageSize  = 1000
)

// BeijingDayStart is when the Beijing day of now began, whatever TZ is set: the
// daily refund limit counts from it.
func BeijingDayStart(now int64) int64 {
	const zone, day = 8 * 60 * 60, 24 * 60 * 60
	return (now+zone)/day*day - zone
}

// EmptyRefund is one refund of requests that returned no output. It credits
// the wallet in the transaction that writes it, and it is no recharge: it is
// neither a top-up nor a redemption code, so it earns the inviter nothing and
// makes nobody a paid user.
type EmptyRefund struct {
	Id        int    `json:"id" gorm:"primaryKey;autoIncrement"`
	UserId    int    `json:"user_id" gorm:"not null;index:idx_empty_refunds_user_created,priority:1"`
	Status    string `json:"status" gorm:"type:varchar(16);not null"`
	Quota     int64  `json:"quota" gorm:"type:bigint;not null"`
	LogCount  int    `json:"log_count" gorm:"not null"`
	CreatedAt int64  `json:"created_at" gorm:"type:bigint;not null;index:idx_empty_refunds_user_created,priority:2;index:idx_empty_refunds_created"`
	RevokedAt int64  `json:"revoked_at" gorm:"type:bigint;not null;default:0"`
	RevokedBy int    `json:"-" gorm:"not null;default:0"`
	// LegacyCode is the redemption code the old refund site paid with; NULL
	// for a refund to the balance.
	LegacyCode *string `json:"-" gorm:"type:varchar(64);uniqueIndex:idx_empty_refunds_legacy_code"`
}

func (EmptyRefund) TableName() string {
	return "empty_refunds"
}

// EmptyRefundLog is one refunded request. LogKey is unique, so no request is
// ever refunded twice. The rest is copied from the usage log, which may be
// cleaned up later.
type EmptyRefundLog struct {
	Id           int    `json:"-" gorm:"primaryKey;autoIncrement"`
	RefundId     int    `json:"-" gorm:"not null;index:idx_empty_refund_logs_refund"`
	UserId       int    `json:"-" gorm:"not null;index:idx_empty_refund_logs_user_time,priority:1"`
	LogKey       string `json:"-" gorm:"type:varchar(80);not null;uniqueIndex:idx_empty_refund_logs_key"`
	RequestId    string `json:"request_id" gorm:"type:varchar(64);not null"`
	LogTime      int64  `json:"log_time" gorm:"type:bigint;not null;index:idx_empty_refund_logs_user_time,priority:2"`
	ModelName    string `json:"model_name" gorm:"type:text;not null"`
	PromptTokens int    `json:"prompt_tokens" gorm:"not null"`
	Quota        int64  `json:"quota" gorm:"type:bigint;not null"`
}

func (EmptyRefundLog) TableName() string {
	return "empty_refund_logs"
}

// emptyRefundLogKey identifies a usage log: by its request id, which stays the
// same when the logs move to another database, or by its id when an old
// version wrote no request id. "" (ClickHouse has no ids) = it cannot be told
// apart, so it cannot be refunded.
func emptyRefundLogKey(id int, requestId string) string {
	if requestId != "" {
		return "req:" + requestId
	}
	if id > 0 {
		return fmt.Sprintf("id:%d", id)
	}
	return ""
}

// Why a charged request without output tokens is not refunded.
const (
	EmptyRefundSkipNotCharged   = "not_charged"  // a free group or a channel test
	EmptyRefundSkipSubscription = "subscription" // a subscription paid for it
	EmptyRefundSkipModel        = "model"        // no text generation, or an excluded model
	EmptyRefundSkipAnswered     = "answered"     // a tool call, an image, text the usage does not count, or no output wanted
	EmptyRefundSkipRefused      = "refused"
	EmptyRefundSkipAborted      = "aborted"
)

// emptyRefundNoOutputModels are models that never report output tokens: the
// list of the old refund site.
var emptyRefundNoOutputModels = regexp.MustCompile(`(?i)` + strings.Join([]string{
	`embed`, `rerank`, `\bbge`, `\bm3e`, `\bgte-`, `\be5-`,
	`\bwhisper`, `transcri`, `tts`, `speech`, `sensevoice`, `cosyvoice`,
	`\bdall-e`, `\bgpt-image`, `stable-diffusion`, `\bsdxl`, `\bsd[-_]?\d`, `\bflux`,
	`imagen`, `seedream`, `seedance`, `\bcogview`, `\bwanx`, `kling`, `kolors`,
	`\bjimeng`, `\bsora`, `\bveo`, `\brunway`, `\bsuno`, `\bmidjourney`, `\bmj[-_]`,
	`moderation`,
}, "|"))

// emptyRefundImageChatModels are models that answer a chat with an image, which
// the usage may not count. They decide only for logs that do not say whether
// the request was answered.
var emptyRefundImageChatModels = regexp.MustCompile(`(?i)-image|nano-?banana`)

// isTextGenerationPath reports whether a request path generates text. A log
// without one, written by an old version, counts as text: the model names
// decide then.
func isTextGenerationPath(path string) bool {
	switch path {
	case "", "/v1/chat/completions", "/pg/chat/completions", "/v1/completions", "/v1/messages", "/v1/responses", "/v1/responses/compact":
		return true
	}
	return strings.HasSuffix(path, ":generateContent") || strings.HasSuffix(path, ":streamGenerateContent")
}

// emptyRefundQuota decides on a consume log with input tokens, a charge and no
// output tokens: what its refund pays, or why it is not refunded.
func emptyRefundQuota(log *Log, setting operation_setting.EmptyRefundSetting) (quota int64, skip string) {
	var other struct {
		BillingSource       string `json:"billing_source"`
		WalletQuotaDeducted int64  `json:"wallet_quota_deducted"`
		RequestPath         string `json:"request_path"`
		ToolUse             struct {
			Calls int `json:"calls"`
		} `json:"tool_use"`
		ToolSurcharges []struct {
			Name string `json:"name"`
		} `json:"tool_surcharges"`
		StreamStatus struct {
			EndReason      string `json:"end_reason"`
			ResponseStatus string `json:"response_status"`
		} `json:"stream_status"`
		AdminInfo struct {
			// Answered is missing in logs of versions before this feature.
			Answered *bool `json:"answered"`
		} `json:"admin_info"`
	}
	_ = common.UnmarshalJsonStr(log.Other, &other)

	quota = int64(log.Quota)
	switch other.BillingSource {
	case "free_group":
		return 0, EmptyRefundSkipNotCharged
	case "subscription":
		// Only the part the wallet paid when the subscription ran out.
		if quota = min(quota, other.WalletQuotaDeducted); quota <= 0 {
			return 0, EmptyRefundSkipSubscription
		}
	case "":
		// Channel tests charge nobody. The playground also has no token, but
		// names what paid for it.
		if log.TokenId == 0 {
			return 0, EmptyRefundSkipNotCharged
		}
	}
	answered := other.AdminInfo.Answered
	if !isTextGenerationPath(other.RequestPath) || emptyRefundNoOutputModels.MatchString(log.ModelName) ||
		answered == nil && emptyRefundImageChatModels.MatchString(log.ModelName) {
		return 0, EmptyRefundSkipModel
	}
	modelName := strings.ToLower(log.ModelName)
	for line := range strings.Lines(strings.ToLower(setting.ExcludedModels)) {
		if part := strings.TrimSpace(line); part != "" && strings.Contains(modelName, part) {
			return 0, EmptyRefundSkipModel
		}
	}
	if other.ToolUse.Calls > 0 || answered != nil && *answered {
		return 0, EmptyRefundSkipAnswered
	}
	for _, surcharge := range other.ToolSurcharges {
		if surcharge.Name == dto.BuildInToolImageGeneration {
			return 0, EmptyRefundSkipAnswered
		}
	}
	// Codex loads its prompt over a Responses WebSocket with a request that
	// asks for no output; an old log does not tell it from an empty answer.
	if answered == nil && strings.Contains(log.RequestId, "-ws-") && other.StreamStatus.ResponseStatus == "completed" {
		return 0, EmptyRefundSkipAnswered
	}
	if !setting.RefundRefused {
		var values map[string]json.RawMessage
		_ = common.UnmarshalJsonStr(log.Other, &values)
		switch publicRejectCode(values) {
		case "refusal", "content_filter", "prompt_blocked":
			return 0, EmptyRefundSkipRefused
		}
	}
	if !setting.RefundAborted {
		switch other.StreamStatus.EndReason {
		case "client_gone", "ping_fail":
			return 0, EmptyRefundSkipAborted
		case "handler_stop":
			// A write to a client that had left, unless the upstream ended
			// the answer.
			if other.StreamStatus.ResponseStatus == "" {
				return 0, EmptyRefundSkipAborted
			}
		}
		// Over a Responses WebSocket a client can also cancel without closing.
		if other.StreamStatus.ResponseStatus == "cancelled" && strings.Contains(log.RequestId, "-ws-") {
			return 0, EmptyRefundSkipAborted
		}
	}
	return quota, ""
}

// EmptyRefundItem is a refundable request on the refund page.
type EmptyRefundItem struct {
	EmptyRefundLog
	// State: "ok" is part of the refund, "deferred" waits for another day's
	// limit, "too_large" costs more than a whole day's limit.
	State string `json:"state"`
}

// EmptyRefundScan is what a user can have refunded now.
type EmptyRefundScan struct {
	// Since and Until bound the requests looked at. The refund gets them back,
	// so that requests made meanwhile do not change the confirmed sum.
	Since         int64             `json:"since"`
	Until         int64             `json:"until"`
	DailyLimit    int64             `json:"daily_limit"`
	Remaining     int64             `json:"remaining"` // of today's limit, before this refund
	Quota         int64             `json:"quota"`     // what the refund pays
	Count         int               `json:"count"`     // its requests
	DeferredCount int               `json:"deferred_count"`
	TooLargeCount int               `json:"too_large_count"`
	Skipped       map[string]int    `json:"skipped"`   // by EmptyRefundSkip*
	Truncated     bool              `json:"truncated"` // more requests exist than one search covers
	Items         []EmptyRefundItem `json:"items"`     // newest first, at most emptyRefundItemLimit

	found []EmptyRefundLog // refundable, oldest first
}

// findEmptyRefundLogs reads the refundable requests between two times.
func findEmptyRefundLogs(ctx context.Context, userId int, since int64, until int64) (*EmptyRefundScan, error) {
	setting := operation_setting.GetEmptyRefundSetting()
	now := common.GetTimestamp()
	scan := &EmptyRefundScan{
		Since:      max(since, setting.StartTime, now-int64(setting.MaxDays)*24*60*60-emptyRefundClockSkew),
		Until:      min(until, now-emptyRefundLogDelay),
		DailyLimit: setting.DailyLimitQuota,
		Skipped:    map[string]int{},
	}
	db, logDB := DB.WithContext(ctx), LOG_DB.WithContext(ctx)
	// Page by page and by id, which follows the time and is indexed with the
	// user. ClickHouse has no ids; its logs are sorted by time and request id.
	clickHouse := common.UsingLogDatabase(common.DatabaseTypeClickHouse)
	order, after, position := "id", "id > ?", []any{}
	if clickHouse {
		order, after, position = "created_at, request_id", "(created_at, request_id) > (?, ?)", []any{scan.Since, ""}
	} else {
		// Without a first id, MySQL reads the user's logs from the beginning.
		// The lowest of many: ids follow the time only roughly.
		first, firstLogs := 0, logDB.Model(&Log{}).Select("id").Where("created_at >= ?", scan.Since-emptyRefundClockSkew).Order("created_at, id").Limit(1000)
		if err := logDB.Table("(?) AS first_logs", firstLogs).Select("COALESCE(MIN(id), 0)").Scan(&first).Error; err != nil || first == 0 {
			return scan, err
		}
		position = []any{first - 1}
	}
	idColumn := "id"
	if common.UsingLogDatabase(common.DatabaseTypeMySQL) {
		// MySQL goes on with a query whose connection was closed. The limit is
		// a little above the controller's.
		idColumn = "/*+ MAX_EXECUTION_TIME(31000) */ id"
	}
	seen := map[string]struct{}{}
	for read := 0; ; {
		var logs []Log
		if err := logDB.
			Select(idColumn, "created_at", "model_name", "prompt_tokens", "quota", "token_id", "request_id", "other").
			Where("user_id = ? AND type = ? AND completion_tokens = 0 AND prompt_tokens > 0 AND quota > 0", userId, LogTypeConsume).
			Where("created_at BETWEEN ? AND ?", scan.Since, scan.Until).Where(after, position...).
			Order(order).Limit(emptyRefundPageSize).Find(&logs).Error; err != nil {
			return nil, err
		}
		var found []EmptyRefundLog
		for i := range logs {
			log := &logs[i]
			quota, skip := emptyRefundQuota(log, setting)
			if skip != "" {
				scan.Skipped[skip]++
				continue
			}
			if key := emptyRefundLogKey(log.Id, log.RequestId); key != "" {
				found = append(found, EmptyRefundLog{UserId: userId, LogKey: key, RequestId: log.RequestId, LogTime: log.CreatedAt,
					ModelName: log.ModelName, PromptTokens: log.PromptTokens, Quota: quota})
			}
		}
		// The log database may be another one, so refunded requests cannot be
		// joined out.
		found, err := dropRefunded(db, found, seen)
		if err != nil {
			return nil, err
		}
		scan.found = append(scan.found, found...)
		if len(logs) < emptyRefundPageSize {
			return scan, nil
		}
		if read += len(logs); read >= emptyRefundReadLimit || len(scan.found) >= emptyRefundScanLimit {
			scan.Truncated = true
			return scan, nil
		}
		last := &logs[len(logs)-1]
		position = []any{last.Id}
		if clickHouse {
			position = []any{last.CreatedAt, last.RequestId}
		}
	}
}

// dropRefunded leaves out the requests that were refunded before, and those
// whose key is in seen or comes twice (a log copied twice). It adds the keys to
// seen.
func dropRefunded(db *gorm.DB, logs []EmptyRefundLog, seen map[string]struct{}) ([]EmptyRefundLog, error) {
	if err := markRefunded(db, logs, seen); err != nil {
		return nil, err
	}
	return dropSeen(logs, seen), nil
}

// markRefunded adds the keys of those requests that were refunded before to
// seen.
func markRefunded(db *gorm.DB, logs []EmptyRefundLog, seen map[string]struct{}) error {
	for chunk := range slices.Chunk(logs, emptyRefundBatchSize) {
		keys := make([]string, len(chunk))
		for i := range chunk {
			keys[i] = chunk[i].LogKey
		}
		var found []string
		if err := db.Model(&EmptyRefundLog{}).Where("log_key IN ?", keys).Pluck("log_key", &found).Error; err != nil {
			return err
		}
		for _, key := range found {
			seen[key] = struct{}{}
		}
	}
	return nil
}

// dropSeen leaves out the requests whose key is in seen or comes twice and adds
// the keys to seen.
func dropSeen(logs []EmptyRefundLog, seen map[string]struct{}) []EmptyRefundLog {
	return slices.DeleteFunc(logs, func(log EmptyRefundLog) bool {
		_, drop := seen[log.LogKey]
		seen[log.LogKey] = struct{}{}
		return drop
	})
}

// plan picks what the refund pays within the rest of the limit of the Beijing
// day of now: oldest first, so that requests do not age out of the period. A
// request that does not fit is left for another day and later, smaller ones
// are still taken. It returns the picked requests.
func (scan *EmptyRefundScan) plan(db *gorm.DB, userId int, now int64) ([]EmptyRefundLog, error) {
	var refundedToday int64
	if err := db.Model(&EmptyRefund{}).Where("user_id = ? AND status = ? AND created_at >= ?", userId, EmptyRefundStatusGranted, BeijingDayStart(now)).
		Select("COALESCE(SUM(quota), 0)").Scan(&refundedToday).Error; err != nil {
		return nil, err
	}
	scan.Remaining = max(scan.DailyLimit-refundedToday, 0)
	scan.Quota, scan.Count, scan.DeferredCount, scan.TooLargeCount = 0, 0, 0, 0
	scan.Items = make([]EmptyRefundItem, 0, len(scan.found))
	var picked []EmptyRefundLog
	for _, log := range scan.found {
		state := "ok"
		switch {
		case log.Quota > scan.DailyLimit:
			state = "too_large"
			scan.TooLargeCount++
		case log.Quota > scan.Remaining-scan.Quota:
			state = "deferred"
			scan.DeferredCount++
		default:
			scan.Quota += log.Quota
			scan.Count++
			picked = append(picked, log)
		}
		scan.Items = append(scan.Items, EmptyRefundItem{EmptyRefundLog: log, State: state})
	}
	slices.Reverse(scan.Items)
	scan.Items = scan.Items[:min(len(scan.Items), emptyRefundItemLimit)]
	return picked, nil
}

// ScanEmptyRefund returns what the user can have refunded now of the last days
// days.
func ScanEmptyRefund(ctx context.Context, userId int, days int) (*EmptyRefundScan, error) {
	now := common.GetTimestamp()
	scan, err := findEmptyRefundLogs(ctx, userId, now-int64(days)*24*60*60, now)
	if err != nil {
		return nil, err
	}
	_, err = scan.plan(DB.WithContext(ctx), userId, now)
	return scan, err
}

var errEmptyRefundChanged = errors.New("the refundable quota changed")

// RefundEmptyResponses credits the user's wallet with the refundable requests
// between since and until, the times of the scan the user saw, if they are
// worth expectedQuota, the sum the user confirmed. When they are not, it
// changes nothing and returns only the new scan.
func RefundEmptyResponses(ctx context.Context, userId int, since int64, until int64, expectedQuota int64) (*EmptyRefund, *EmptyRefundScan, error) {
	scan, err := findEmptyRefundLogs(ctx, userId, since, until)
	if err != nil {
		return nil, nil, err
	}
	var refund *EmptyRefund
	err = DB.Transaction(func(tx *gorm.DB) error {
		// First: no plain SELECT may run before this lock (bonus.go). It makes
		// the refunds of one user wait for each other on every node.
		acct, err := lockBonusAccount(tx, userId)
		if err != nil {
			return err
		}
		if acct.DeletedAt.Valid {
			return gorm.ErrRecordNotFound
		}
		if scan.found, err = dropRefunded(tx, scan.found, map[string]struct{}{}); err != nil {
			return err
		}
		now := common.GetTimestamp()
		logs, err := scan.plan(tx, userId, now)
		if err != nil {
			return err
		}
		if len(logs) == 0 || scan.Quota != expectedQuota {
			return errEmptyRefundChanged
		}
		refund = &EmptyRefund{UserId: userId, Status: EmptyRefundStatusGranted, Quota: scan.Quota, LogCount: len(logs), CreatedAt: now}
		if err := tx.Create(refund).Error; err != nil {
			return err
		}
		for i := range logs {
			logs[i].RefundId = refund.Id
		}
		if err := tx.CreateInBatches(logs, emptyRefundBatchSize).Error; err != nil {
			return err
		}
		// The refund is ordinary balance: wallet_spent_quota stays, so an
		// expiring bonus the requests used up does not come back, and no paid
		// money can expire with it (bookWalletRefundTx).
		return addEmptyRefundQuotaTx(tx, userId, refund.Quota)
	})
	if errors.Is(err, errEmptyRefundChanged) {
		return nil, scan, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if err := cacheIncrUserQuota(userId, refund.Quota); err != nil {
		common.SysError(common.LogText("failed to sync the empty response refund of user %d to the quota cache: %s", userId, err.Error()))
	}
	RecordTaskBillingLog(RecordTaskBillingLogParams{
		UserId:  userId,
		LogType: LogTypeRefund,
		Content: []*common.Message{common.NewMessage("Refund for {{count}} requests without output", map[string]any{"count": refund.LogCount})},
		Quota:   int(refund.Quota),
		Other:   NewLogOther(),
	})
	return refund, nil, nil
}

// addEmptyRefundQuotaTx moves a refund (negative: a refund taken back) between
// the wallet and the used quota. One UPDATE by primary key, Unscoped: a
// soft-delete condition can deadlock with relay debits on MySQL.
func addEmptyRefundQuotaTx(tx *gorm.DB, userId int, quota int64) error {
	result := tx.Unscoped().Model(&User{}).Where("id = ? AND quota <= ?", userId, common.MaxWalletQuota-max(quota, 0)).
		Updates(map[string]any{"quota": gorm.Expr("quota + ?", quota), "used_quota": gorm.Expr("used_quota - ?", quota)})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrWalletQuotaLimitExceeded
	}
	return nil
}

// RevokeEmptyRefund takes a refund back: from the user's wallet, which may go
// below zero like a manual deduction, or by disabling the code the old refund
// site paid with, as long as nobody redeemed it. Its requests stay refunded.
func RevokeEmptyRefund(id int, operatorId int, operatorRole int) (*EmptyRefund, error) {
	var refund EmptyRefund
	if err := DB.Take(&refund, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, common.NewMessage("The refund does not exist")
		}
		return nil, err
	}
	err := DB.Transaction(func(tx *gorm.DB) error {
		if refund.LegacyCode == nil {
			if _, err := lockBonusAccount(tx, refund.UserId); err != nil {
				return err
			}
		} else {
			// The money is in the code. Its row is what Redeem locks first.
			var code Redemption
			if err := lockForUpdate(tx.Unscoped()).Where(commonKeyCol+" = ?", *refund.LegacyCode).Limit(1).Find(&code).Error; err != nil {
				return err
			}
			if code.Status == common.RedemptionCodeStatusUsed {
				return common.NewMessage("The redemption code of this refund was already redeemed")
			}
			if err := tx.Unscoped().Model(&Redemption{}).Where("id = ?", code.Id).Update("status", common.RedemptionCodeStatusDisabled).Error; err != nil {
				return err
			}
		}
		var user User
		if err := tx.Unscoped().Select("id", "role").Take(&user, refund.UserId).Error; err != nil {
			return err
		}
		if operatorRole != common.RoleRootUser && operatorRole <= user.Role {
			return common.NewMessage("No permission to update users of same or higher permission level")
		}
		refund.Status, refund.RevokedAt, refund.RevokedBy = EmptyRefundStatusRevoked, common.GetTimestamp(), operatorId
		result := tx.Model(&EmptyRefund{}).Where("id = ? AND status = ?", id, EmptyRefundStatusGranted).
			Updates(map[string]any{"status": refund.Status, "revoked_at": refund.RevokedAt, "revoked_by": operatorId})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return common.NewMessage("The refund was already taken back")
		}
		if refund.LegacyCode != nil {
			return nil
		}
		return addEmptyRefundQuotaTx(tx, refund.UserId, -refund.Quota)
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, common.NewMessage("User does not exist")
	}
	if err != nil {
		return nil, err
	}
	if refund.LegacyCode == nil {
		if err := cacheIncrUserQuota(refund.UserId, -refund.Quota); err != nil {
			common.SysError(common.LogText("failed to sync the empty response refund of user %d to the quota cache: %s", refund.UserId, err.Error()))
		}
	}
	return &refund, nil
}

// EmptyRefundRecord is a refund in a list.
type EmptyRefundRecord struct {
	EmptyRefund
	Username string `json:"username,omitempty"` // administrators only
	Imported bool   `json:"imported"`           // paid by the old refund site with a redemption code
	Code     string `json:"code,omitempty"`     // that code, for its owner only
	// CodeUsable: the code is not redeemed, disabled, deleted or expired yet.
	CodeUsable bool `json:"code_usable,omitempty"`
}

// ListEmptyRefunds returns a page of refunds, newest first: the user's own, or
// with userId 0 everyone's, narrowed to the user whose name or id is keyword.
func ListEmptyRefunds(userId int, keyword string, startIdx int, num int) (records []EmptyRefundRecord, total int64, err error) {
	query := DB.Model(&EmptyRefund{})
	if userId > 0 {
		query = query.Where("user_id = ?", userId)
	} else if keyword != "" {
		id, _ := strconv.Atoi(keyword)
		query = query.Where("user_id IN (?)", DB.Unscoped().Model(&User{}).Select("id").Where("id = ? OR username = ?", id, keyword))
	}
	if err = query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var refunds []EmptyRefund
	if err = query.Order("created_at DESC, id DESC").Offset(startIdx).Limit(num).Find(&refunds).Error; err != nil {
		return nil, 0, err
	}
	records = make([]EmptyRefundRecord, len(refunds))
	var userIds []int
	var codes []string
	for i, refund := range refunds {
		records[i] = EmptyRefundRecord{EmptyRefund: refund, Imported: refund.LegacyCode != nil}
		userIds = append(userIds, refund.UserId)
		if records[i].Imported {
			codes = append(codes, *refund.LegacyCode)
			if userId > 0 {
				records[i].Code = *refund.LegacyCode
			}
		}
	}
	if userId == 0 {
		names, err := usernamesByIds(userIds)
		if err != nil {
			return nil, 0, err
		}
		for i := range records {
			records[i].Username = names[records[i].UserId]
		}
	}
	if len(codes) > 0 {
		var usable []string
		if err := DB.Model(&Redemption{}).Where(commonKeyCol+" IN ? AND status = ? AND (expired_time = 0 OR expired_time >= ?)",
			codes, common.RedemptionCodeStatusEnabled, common.GetTimestamp()).Pluck(commonKeyCol, &usable).Error; err != nil {
			return nil, 0, err
		}
		for i := range records {
			records[i].CodeUsable = records[i].Imported && slices.Contains(usable, *records[i].LegacyCode)
		}
	}
	return records, total, nil
}

func usernamesByIds(ids []int) (map[int]string, error) {
	var users []User
	if err := DB.Unscoped().Select("id", "username").Where("id IN ?", ids).Find(&users).Error; err != nil {
		return nil, err
	}
	names := make(map[int]string, len(users))
	for _, user := range users {
		names[user.Id] = user.Username
	}
	return names, nil
}

// ListEmptyRefundLogs returns a page of a refund's requests, newest first.
// userId 0 reads any user's refund.
func ListEmptyRefundLogs(refundId int, userId int, startIdx int, num int) (logs []EmptyRefundLog, total int64, err error) {
	query := DB.Model(&EmptyRefundLog{}).Where("refund_id = ?", refundId)
	if userId > 0 {
		query = query.Where("user_id = ?", userId)
	}
	if err = query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	err = query.Order("log_time DESC, id DESC").Offset(startIdx).Limit(num).Find(&logs).Error
	return logs, total, err
}

// EmptyRefundTotals sums refunds that were not taken back.
type EmptyRefundTotals struct {
	UserCount   int64 `json:"user_count"`
	RefundCount int64 `json:"refund_count"`
	LogCount    int64 `json:"log_count"`
	Quota       int64 `json:"quota"`
}

// EmptyRefundTopUser is one of the users who got the most back.
type EmptyRefundTopUser struct {
	UserId      int    `json:"user_id"`
	Username    string `json:"username"`
	RefundCount int64  `json:"refund_count"`
	LogCount    int64  `json:"log_count"`
	Quota       int64  `json:"quota"`
}

const emptyRefundTotalColumns = "COUNT(*) AS refund_count, COALESCE(SUM(log_count), 0) AS log_count, COALESCE(SUM(quota), 0) AS quota"

// GetEmptyRefundTotals sums the refunds since a time, of one user or, with
// userId 0, of all.
func GetEmptyRefundTotals(userId int, since int64) (totals EmptyRefundTotals, err error) {
	query := DB.Model(&EmptyRefund{}).Where("status = ? AND created_at >= ?", EmptyRefundStatusGranted, since)
	if userId > 0 {
		query = query.Where("user_id = ?", userId)
	}
	err = query.Select("COUNT(DISTINCT user_id) AS user_count, " + emptyRefundTotalColumns).Scan(&totals).Error
	return totals, err
}

// GetEmptyRefundTopUsers returns the ten users who got the most back.
func GetEmptyRefundTopUsers() ([]EmptyRefundTopUser, error) {
	top := []EmptyRefundTopUser{}
	if err := DB.Model(&EmptyRefund{}).Where("status = ?", EmptyRefundStatusGranted).
		Select("user_id, " + emptyRefundTotalColumns).Group("user_id").Order("quota DESC, user_id").Limit(10).Scan(&top).Error; err != nil {
		return nil, err
	}
	var userIds []int
	for _, user := range top {
		userIds = append(userIds, user.UserId)
	}
	names, err := usernamesByIds(userIds)
	for i := range top {
		top[i].Username = names[top[i].UserId]
	}
	return top, err
}
