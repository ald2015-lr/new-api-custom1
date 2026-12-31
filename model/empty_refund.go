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

	"golang.org/x/sync/errgroup"
	"gorm.io/gorm"
)

const (
	EmptyRefundStatusGranted = "granted"
	// EmptyRefundStatusRevoked: taken back by an administrator, or a code the
	// old refund site revoked. Its requests stay refunded: nobody can claim
	// them again.
	EmptyRefundStatusRevoked = "revoked"

	// emptyRefundBatchSize is how many requests one query looks up or writes.
	// With a longer IN list MySQL can run out of range_optimizer_max_mem_size:
	// it then reads the whole table instead of using the index.
	emptyRefundBatchSize = 500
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
	Id int `json:"-" gorm:"primaryKey;autoIncrement"`
	// RefundId is the EmptyRefund, or minus the id of an OutageRefund.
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
	if waited := setting.AbortedWaitSeconds > 0 && log.UseTime >= setting.AbortedWaitSeconds; !setting.RefundAborted && !waited {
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
	Skipped       map[string]int    `json:"skipped"`   // by EmptyRefundSkip*; answers leave it empty
	Truncated     bool              `json:"truncated"` // more requests exist than one search covers
	Items         []EmptyRefundItem `json:"items"`     // newest first, at most emptyRefundItemLimit

	found []EmptyRefundLog // refundable, oldest first
}

// findEmptyRefundLogs reads the refundable requests between two times. Nobody
// waits for a page when complete is set: it then reads all of them, however
// long that takes.
func findEmptyRefundLogs(ctx context.Context, userId int, since int64, until int64, setting operation_setting.EmptyRefundSetting, complete bool) (*EmptyRefundScan, error) {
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
	} else if complete {
		// Older logs that were copied here later can have higher ids.
		position = []any{0}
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
	if !complete && common.UsingLogDatabase(common.DatabaseTypeMySQL) {
		// MySQL goes on with a query whose connection was closed. The limit is
		// a little above the controller's.
		idColumn = "/*+ MAX_EXECUTION_TIME(31000) */ id"
	}
	seen := map[string]struct{}{}
	for read := 0; ; {
		var logs []Log
		if err := logDB.
			Select(idColumn, "created_at", "model_name", "prompt_tokens", "quota", "use_time", "token_id", "request_id", "other").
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
		if read += len(logs); !complete && (read >= emptyRefundReadLimit || len(scan.found) >= emptyRefundScanLimit) {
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
	for chunk := range slices.Chunk(logs, emptyRefundBatchSize) {
		keys := make([]string, len(chunk))
		for i := range chunk {
			keys[i] = chunk[i].LogKey
		}
		var found []string
		if err := db.Model(&EmptyRefundLog{}).Where("log_key IN ?", keys).Pluck("log_key", &found).Error; err != nil {
			return nil, err
		}
		for _, key := range found {
			seen[key] = struct{}{}
		}
	}
	return slices.DeleteFunc(logs, func(log EmptyRefundLog) bool {
		_, drop := seen[log.LogKey]
		seen[log.LogKey] = struct{}{}
		return drop
	}), nil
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
	scan, err := findEmptyRefundLogs(ctx, userId, now-int64(days)*24*60*60, now, operation_setting.GetEmptyRefundSetting(), false)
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
	scan, err := findEmptyRefundLogs(ctx, userId, since, until, operation_setting.GetEmptyRefundSetting(), false)
	if err != nil {
		return nil, nil, err
	}
	refund, err := scan.pay(userId, expectedQuota)
	if refund != nil || err != nil {
		return refund, nil, err
	}
	return nil, scan, nil
}

// pay credits the user's wallet with the requests found, within the day's limit
// of the scan. When they are not worth expectedQuota any more it changes
// nothing, returns nil and leaves the new sums in scan.
func (scan *EmptyRefundScan) pay(userId int, expectedQuota int64) (*EmptyRefund, error) {
	var refund *EmptyRefund
	err := DB.Transaction(func(tx *gorm.DB) error {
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
		return addRefundQuotaTx(tx, userId, refund.Quota, refund.Quota)
	})
	if errors.Is(err, errEmptyRefundChanged) {
		return nil, nil
	}
	if err != nil {
		return nil, err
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
	return refund, nil
}

// EmptyRefundUser is what RefundAllOfUser refunded, or would refund.
type EmptyRefundUser struct {
	UserId         int
	Username       string
	EmptyRefundSum                // the refundable requests; RefundCount is how many refunds paid them
	BeforeStart    EmptyRefundSum // of these, made before the refund start time; all of them when none is set
	FirstAt        int64          // when the first and the last of them were made
	LastAt         int64
	Models         map[string]EmptyRefundSum
	Skipped        map[string]int    // by EmptyRefundSkip*
	Earlier        EmptyRefundTotals // refunded before, by this site or the old one
	// UnknownCodes are the codes the old refund site gave the user for requests
	// that are not known here: it may have paid for some of BeforeStart.
	UnknownCodes EmptyRefundSum
}

// RefundAllOfUser credits the wallet of the user of that name with every
// refundable request in the usage logs, for the site's owner: neither the
// refund period nor the daily limit applies, and with beforeStart not even the
// start time. What is refunded and what is not stays the same as for the user,
// and no request is refunded twice. Without apply it only counts. An error may
// come with what was paid until then.
func RefundAllOfUser(username string, beforeStart bool, apply bool) (EmptyRefundUser, error) {
	result := EmptyRefundUser{Models: map[string]EmptyRefundSum{}}
	setting := operation_setting.GetEmptyRefundSetting()
	startTime := setting.StartTime
	if beforeStart {
		setting.StartTime = 0
	} else if startTime == 0 {
		return result, errors.New(common.LogText("no refund start time is set, so --after-start-time has nothing to go by"))
	}
	var user User
	if err := DB.Select("id", "username").Where("username = ?", username).Take(&user).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return result, errors.New(common.LogText("there is no user named %s", username))
		}
		return result, err
	}
	earlier, err := GetEmptyRefundTotals(user.Id, 0)
	if err != nil {
		return result, err
	}
	result.UserId, result.Username, result.Earlier = user.Id, user.Username, earlier
	now := common.GetTimestamp()
	setting.MaxDays, setting.DailyLimitQuota = int(now/(24*60*60)), common.MaxWalletQuota
	scan, err := findEmptyRefundLogs(context.Background(), user.Id, 0, now, setting, true)
	if err != nil {
		return result, err
	}
	result.Skipped = scan.Skipped
	var knownCodes []string
	if err := DB.Model(&EmptyRefund{}).Where("user_id = ? AND legacy_code IS NOT NULL", user.Id).Pluck("legacy_code", &knownCodes).Error; err != nil {
		return result, err
	}
	var codes []Redemption
	namePrefix := emptyRefundCodePrefix + user.Username + "-"
	if err := DB.Unscoped().Where("name LIKE ? ESCAPE '!'", escapeLikeLiteral(namePrefix, "!")+"%").Find(&codes).Error; err != nil {
		return result, err
	}
	for i := range codes {
		code := &codes[i]
		// The time follows, unless the code is of a user with a longer name.
		ofUser := !strings.Contains(strings.TrimPrefix(code.Name, namePrefix), "-")
		paid := code.Status == common.RedemptionCodeStatusUsed || isUsableRedemption(code)
		if ofUser && paid && !slices.Contains(knownCodes, code.Key) {
			result.UnknownCodes.RefundCount++
			result.UnknownCodes.Quota += int64(code.Quota)
		}
	}
	// Billing waits for each transaction.
	for logs := range slices.Chunk(scan.found, emptyRefundScanLimit) {
		part := *scan
		part.found = logs
		quota := sumEmptyRefundQuota(logs)
		if apply {
			refund, err := part.pay(user.Id, quota)
			if err != nil {
				return result, err
			}
			if refund == nil {
				return result, errors.New(common.LogText("some of the requests were just refunded, by the user or by another run of this command"))
			}
		}
		result.RefundCount++
		for _, log := range logs {
			result.LogCount++
			result.Quota += log.Quota
			sum := result.Models[log.ModelName]
			sum.LogCount++
			sum.Quota += log.Quota
			result.Models[log.ModelName] = sum
			if startTime == 0 || log.LogTime < startTime {
				result.BeforeStart.LogCount++
				result.BeforeStart.Quota += log.Quota
			}
			if result.FirstAt == 0 || log.LogTime < result.FirstAt {
				result.FirstAt = log.LogTime
			}
			result.LastAt = max(result.LastAt, log.LogTime)
		}
	}
	return result, nil
}

// addRefundQuotaTx adds credit to the wallet and takes used off the used quota;
// both are negative for a refund taken back. One UPDATE by primary key,
// Unscoped: a soft-delete condition can deadlock with relay debits on MySQL.
func addRefundQuotaTx(tx *gorm.DB, userId int, credit int64, used int64) error {
	result := tx.Unscoped().Model(&User{}).Where("id = ? AND quota <= ?", userId, common.MaxWalletQuota-max(credit, 0)).
		Updates(map[string]any{"quota": gorm.Expr("quota + ?", credit), "used_quota": gorm.Expr("used_quota - ?", used)})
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
		result := tx.Model(&EmptyRefund{}).Where("id = ? AND status = ? AND quota = ?", id, EmptyRefundStatusGranted, refund.Quota).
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
		return addRefundQuotaTx(tx, refund.UserId, -refund.Quota, -refund.Quota)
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

// Which refunds to read: those this site paid to the balance, or those imported
// from the old refund site, which paid them with redemption codes.
const (
	EmptyRefundSourceSite     = "site"
	EmptyRefundSourceImported = "imported"
)

// emptyRefundQuery selects the refunds of one source, or with "" of both, since
// a time, or with 0 all. It can be the start of several queries.
func emptyRefundQuery(source string, since int64) *gorm.DB {
	query := DB.Model(&EmptyRefund{})
	if since > 0 {
		query = query.Where("empty_refunds.created_at >= ?", since)
	}
	switch source {
	case EmptyRefundSourceSite:
		query = query.Where("legacy_code IS NULL")
	case EmptyRefundSourceImported:
		query = query.Where("legacy_code IS NOT NULL")
	}
	return query.Session(&gorm.Session{})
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

// EmptyRefundFilter narrows the administrator's list of refunds. The zero value
// lists all of them.
type EmptyRefundFilter struct {
	UserId  int
	Keyword string // a username or a user id
	Source  string // EmptyRefundSource*
	Since   int64
}

// EmptyRefundSum adds up refunds.
type EmptyRefundSum struct {
	RefundCount int64 `json:"refund_count"`
	LogCount    int64 `json:"log_count"`
	Quota       int64 `json:"quota"`
}

// emptyRefundSumColumns fill an EmptyRefundSum.
const emptyRefundSumColumns = "COUNT(*) AS refund_count, COALESCE(SUM(log_count), 0) AS log_count, COALESCE(SUM(quota), 0) AS quota"

// EmptyRefundSums adds up all refunds of a list, not only those of its page.
// Every refund is in exactly one of them.
type EmptyRefundSums struct {
	Site     EmptyRefundSum `json:"site"`
	Imported EmptyRefundSum `json:"imported"`
	Revoked  EmptyRefundSum `json:"revoked"` // taken back, of either source
}

// ListEmptyRefunds returns a page of refunds, newest first, and the sums of the
// whole list: the user's own, or with ownerId 0 those of everyone that match
// filter.
func ListEmptyRefunds(ownerId int, filter EmptyRefundFilter, startIdx int, num int) (records []EmptyRefundRecord, sums EmptyRefundSums, err error) {
	query, columns := emptyRefundQuery(filter.Source, filter.Since), "empty_refunds.*"
	if ownerId > 0 {
		query = query.Where("user_id = ?", ownerId)
	} else {
		columns += ", (SELECT username FROM users WHERE users.id = empty_refunds.user_id) AS username"
		if filter.UserId > 0 {
			query = query.Where("user_id = ?", filter.UserId)
		}
		if filter.Keyword != "" {
			// By id also when the user is gone.
			id, _ := strconv.Atoi(filter.Keyword)
			query = query.Where("user_id = ? OR user_id IN (?)", id, DB.Unscoped().Model(&User{}).Select("id").Where("username = ?", filter.Keyword))
		}
	}
	query = query.Session(&gorm.Session{})

	// Both at once: the database may be far away.
	var group errgroup.Group
	records = []EmptyRefundRecord{} // Scan leaves it as it is without rows
	group.Go(func() error {
		return query.Select(columns).Order("empty_refunds.created_at DESC, empty_refunds.id DESC").Offset(startIdx).Limit(num).Scan(&records).Error
	})
	var parts []struct {
		Part string
		EmptyRefundSum
	}
	group.Go(func() error {
		return query.Select("CASE WHEN status <> ? THEN 'revoked' WHEN legacy_code IS NULL THEN 'site' ELSE 'imported' END AS part, "+emptyRefundSumColumns, EmptyRefundStatusGranted).
			Group("part").Scan(&parts).Error
	})
	if err = group.Wait(); err != nil {
		return nil, sums, err
	}
	for _, part := range parts {
		switch part.Part {
		case "site":
			sums.Site = part.EmptyRefundSum
		case "imported":
			sums.Imported = part.EmptyRefundSum
		default:
			sums.Revoked = part.EmptyRefundSum
		}
	}

	var codes []string
	for i := range records {
		if code := records[i].LegacyCode; code != nil {
			records[i].Imported = true
			codes = append(codes, *code)
			if ownerId > 0 {
				records[i].Code = *code
			}
		}
	}
	if len(codes) > 0 {
		var usable []string
		if err := DB.Model(&Redemption{}).Where(commonKeyCol+" IN ? AND status = ? AND (expired_time = 0 OR expired_time >= ?)",
			codes, common.RedemptionCodeStatusEnabled, common.GetTimestamp()).Pluck(commonKeyCol, &usable).Error; err != nil {
			return nil, sums, err
		}
		for i := range records {
			records[i].CodeUsable = records[i].Imported && slices.Contains(usable, *records[i].LegacyCode)
		}
	}
	return records, sums, nil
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
	UserCount int64 `json:"user_count"`
	EmptyRefundSum
}

// GetEmptyRefundTotals sums a user's refunds since a time.
func GetEmptyRefundTotals(userId int, since int64) (totals EmptyRefundTotals, err error) {
	err = emptyRefundQuery("", since).Where("user_id = ? AND status = ?", userId, EmptyRefundStatusGranted).
		Select("COUNT(DISTINCT user_id) AS user_count, " + emptyRefundSumColumns).Scan(&totals).Error
	return totals, err
}

// EmptyRefundTopUser is one of the users who got the most back.
type EmptyRefundTopUser struct {
	UserId   int    `json:"user_id"`
	Username string `json:"username"` // "" when the user is gone
	EmptyRefundSum
	// UsedBeforeRefunds is all the quota the user ever used, an *int64. A refund
	// of this site lowers users.used_quota, so it is added back; one of the old
	// site never did. The pointer is nil when the user is gone (null in JSON);
	// without a pointer the field is left out, for readers who may not see it.
	UsedBeforeRefunds any `json:"used_before_refunds,omitempty" gorm:"-"`
}

// EmptyRefundOverview sums the refunds that were not taken back and names the
// ten users who got the most.
type EmptyRefundOverview struct {
	// These hold the refunds of both sites, for scripts that read them. The
	// console shows Site and Imported: summed up, months-old imported refunds
	// look like money this site has just paid.
	Today    EmptyRefundTotals    `json:"today"`
	Total    EmptyRefundTotals    `json:"total"`
	TopUsers []EmptyRefundTopUser `json:"top_users"`

	Site struct {
		Today          EmptyRefundTotals    `json:"today"`
		Total          EmptyRefundTotals    `json:"total"`
		TopUsers       []EmptyRefundTopUser `json:"top_users"`
		TopUsers30Days []EmptyRefundTopUser `json:"top_users_30_days"`
	} `json:"site"`
	Imported struct {
		Total    EmptyRefundTotals    `json:"total"` // all zero when nothing was imported
		LastAt   int64                `json:"last_at"`
		TopUsers []EmptyRefundTopUser `json:"top_users"`
	} `json:"imported"`
}

// GetEmptyRefundOverview reads the whole overview at the time now with two
// queries that run at once: the database may be far away.
func GetEmptyRefundOverview(now int64) (*EmptyRefundOverview, error) {
	overview := &EmptyRefundOverview{}
	today := BeijingDayStart(now)
	parts := []struct {
		source string
		since  int64
		totals *EmptyRefundTotals
		top    *[]EmptyRefundTopUser
	}{
		{"", today, &overview.Today, nil},
		{"", 0, &overview.Total, &overview.TopUsers},
		{EmptyRefundSourceSite, today, &overview.Site.Today, nil},
		{EmptyRefundSourceSite, 0, &overview.Site.Total, &overview.Site.TopUsers},
		{EmptyRefundSourceSite, now - 30*24*60*60, nil, &overview.Site.TopUsers30Days},
		{EmptyRefundSourceImported, 0, &overview.Imported.Total, &overview.Imported.TopUsers},
	}
	var totalsSQL, topSQL []string
	var totalsQueries, topQueries []any
	for i, part := range parts {
		query := emptyRefundQuery(part.source, part.since).Where("status = ?", EmptyRefundStatusGranted).Session(&gorm.Session{})
		selectPart := fmt.Sprintf("SELECT * FROM (?) AS part_%d", i)
		if part.totals != nil {
			totalsSQL = append(totalsSQL, selectPart)
			totalsQueries = append(totalsQueries, query.Select(fmt.Sprintf("%d AS part, COALESCE(MAX(created_at), 0) AS last_at, COUNT(DISTINCT user_id) AS user_count, ", i)+emptyRefundSumColumns))
		}
		if part.top != nil {
			*part.top = []EmptyRefundTopUser{}
			topSQL = append(topSQL, selectPart)
			topQueries = append(topQueries, query.Select(fmt.Sprintf("%d AS part, user_id, ", i)+emptyRefundSumColumns).Group("user_id").Order("quota DESC, user_id").Limit(10))
		}
	}

	var group errgroup.Group
	var totals []struct {
		Part   int
		LastAt int64
		EmptyRefundTotals
	}
	group.Go(func() error {
		return DB.Raw(strings.Join(totalsSQL, " UNION ALL "), totalsQueries...).Scan(&totals).Error
	})
	var top []struct {
		Part int
		EmptyRefundTopUser
		UsedQuota *int64
		SiteQuota int64
	}
	group.Go(func() error {
		siteQuota := emptyRefundQuery(EmptyRefundSourceSite, 0).Where("user_id = top_users.user_id AND status = ?", EmptyRefundStatusGranted).Select("COALESCE(SUM(quota), 0)")
		return DB.Table("(?) AS top_users", DB.Raw(strings.Join(topSQL, " UNION ALL "), topQueries...)).
			Joins("LEFT JOIN users ON users.id = top_users.user_id").
			Select("top_users.*, users.username, users.used_quota, (?) AS site_quota", siteQuota).
			Order("top_users.part, top_users.quota DESC, top_users.user_id").Scan(&top).Error
	})
	if err := group.Wait(); err != nil {
		return nil, err
	}
	for _, row := range totals {
		*parts[row.Part].totals = row.EmptyRefundTotals
		if parts[row.Part].source == EmptyRefundSourceImported {
			overview.Imported.LastAt = row.LastAt
		}
	}
	for _, row := range top {
		var used *int64
		if row.UsedQuota != nil {
			used = common.GetPointer(*row.UsedQuota + row.SiteQuota)
		}
		row.UsedBeforeRefunds = used
		list := parts[row.Part].top
		*list = append(*list, row.EmptyRefundTopUser)
	}
	return overview, nil
}
