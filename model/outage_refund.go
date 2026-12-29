package model

import (
	"maps"
	"slices"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"

	"gorm.io/gorm"
)

// outageLogStep is how many seconds of logs one query reads.
const outageLogStep = 10 * 60

// OutageRefund is what one user got back after a service failure: everything
// their requests to the failing models had cost, and a compensation. The
// requests are in EmptyRefundLog with minus its id as their RefundId: the unique
// LogKey there keeps every request from being refunded twice, whichever way.
type OutageRefund struct {
	Id                int    `gorm:"primaryKey;autoIncrement"`
	UserId            int    `gorm:"not null;index:idx_outage_refunds_user"`
	ModelPrefix       string `gorm:"type:varchar(191);not null"`
	WindowStart       int64  `gorm:"type:bigint;not null"`
	WindowEnd         int64  `gorm:"type:bigint;not null"`
	LogCount          int    `gorm:"not null"`
	Quota             int64  `gorm:"type:bigint;not null"` // back to the wallet, without Bonus
	SubscriptionQuota int64  `gorm:"type:bigint;not null"` // back to subscriptions
	Bonus             int64  `gorm:"type:bigint;not null"`
	CreatedAt         int64  `gorm:"type:bigint;not null"`
}

func (OutageRefund) TableName() string {
	return "outage_refunds"
}

// OutageRefundSpec names the requests that a service failure hit.
type OutageRefundSpec struct {
	ModelPrefix   string // of the model names in the usage logs
	Since, Until  int64  // when the requests ended, both included
	Bonus         int64  // for every user who called
	IncludeFailed bool   // also for those whose requests all failed and cost nothing
}

// OutageRefundUser is what a user got back, or would get.
type OutageRefundUser struct {
	UserId            int
	Username          string
	LogCount          int
	Quota             int64
	SubscriptionQuota int64
	Bonus             int64
}

// OutageRefundResult sums up what RefundOutage did or would do.
type OutageRefundResult struct {
	Models            map[string]int // the charged requests found, by model
	Users             int            // who got something
	Compensated       int            // of them, with a compensation
	LogCount          int
	Quota             int64
	SubscriptionQuota int64
	Bonus             int64
	CompensatedBefore int // users with a compensation for a time that overlaps, whatever the models
	RefundedBefore    int // requests refunded before, by whichever way
	Tasks             int // requests for videos and the like: the gateway refunds failed ones itself
	SubscriptionOver  int // requests of a subscription that ended or was reset since
	Blocked           int // users who are disabled or deleted: they get nothing
	FailedOnly        int // users whose requests all failed, unless IncludeFailed
}

// outageCharge is a request and who paid for it.
type outageCharge struct {
	log            EmptyRefundLog
	wallet         int64
	subscription   int64
	subscriptionId int
}

// RefundOutage gives the users their money back for all requests of spec,
// answered or not, and each of them a compensation. No request is refunded
// twice, not by the empty response refund either, and nobody is compensated
// twice for times that overlap: it can run again. A subscription gets back what
// it paid. Without apply it only counts. report is called for every user who
// gets something. An error may come with what was paid until then.
func RefundOutage(spec OutageRefundSpec, apply bool, report func(OutageRefundUser)) (OutageRefundResult, error) {
	result := OutageRefundResult{Models: map[string]int{}}
	charges, err := findOutageCharges(spec, &result)
	if err != nil {
		return result, err
	}
	condition, pattern, err := buildLogLikeCondition("model_name", spec.ModelPrefix+"%")
	if err != nil {
		return result, err
	}
	var failed []int
	if err := LOG_DB.Model(&Log{}).Distinct("user_id").Where("type = ? AND created_at BETWEEN ? AND ?", LogTypeError, spec.Since, spec.Until).
		Where(condition, pattern).Pluck("user_id", &failed).Error; err != nil {
		return result, err
	}
	for _, id := range failed {
		if _, called := charges[id]; called || id == 0 {
			continue
		}
		if spec.IncludeFailed {
			charges[id] = nil
		} else {
			result.FailedOnly++
		}
	}

	userIds := slices.Sorted(maps.Keys(charges))
	names := map[int]string{}
	for ids := range slices.Chunk(userIds, emptyRefundBatchSize) {
		var users []User
		if err := DB.Select("id", "username").Where("id IN ? AND status = ?", ids, common.UserStatusEnabled).Find(&users).Error; err != nil {
			return result, err
		}
		for _, user := range users {
			names[user.Id] = user.Username
		}
	}
	for _, userId := range userIds {
		name, active := names[userId]
		if !active {
			result.Blocked++
			continue
		}
		paid := OutageRefundUser{UserId: userId, Username: name}
		// Billing waits for each transaction. Without a charge there is still
		// the compensation.
		parts := slices.Collect(slices.Chunk(charges[userId], emptyRefundScanLimit))
		if len(parts) == 0 {
			parts = [][]outageCharge{nil}
		}
		var payErr error
		compensatedBefore := false
		for _, part := range parts {
			var refund OutageRefund
			var left outageLeftOut
			if refund, left, payErr = payOutageRefund(spec, userId, part, paid.Bonus > 0, apply); payErr != nil {
				break
			}
			paid.LogCount += refund.LogCount
			paid.Quota += refund.Quota
			paid.SubscriptionQuota += refund.SubscriptionQuota
			paid.Bonus += refund.Bonus
			compensatedBefore = compensatedBefore || left.compensatedBefore
			result.RefundedBefore += left.refundedBefore
			result.SubscriptionOver += left.subscriptionOver
		}
		if compensatedBefore {
			result.CompensatedBefore++
		}
		if paid.LogCount > 0 || paid.Bonus > 0 {
			result.Users++
			if paid.Bonus > 0 {
				result.Compensated++
			}
			result.LogCount += paid.LogCount
			result.Quota += paid.Quota
			result.SubscriptionQuota += paid.SubscriptionQuota
			result.Bonus += paid.Bonus
			report(paid)
		}
		if payErr != nil {
			return result, payErr
		}
	}
	return result, nil
}

// findOutageCharges returns the charged requests of each user who called the
// models of spec, and counts them in result. Who called them for free, or only
// had requests that are not refunded, is there without a charge.
func findOutageCharges(spec OutageRefundSpec, result *OutageRefundResult) (map[int][]outageCharge, error) {
	condition, pattern, err := buildLogLikeCondition("model_name", spec.ModelPrefix+"%")
	if err != nil {
		return nil, err
	}
	charges := map[int][]outageCharge{}
	seen := map[string]struct{}{} // a log may have been copied twice
	for from := spec.Since; from <= spec.Until; from += outageLogStep {
		var logs []Log
		if err := LOG_DB.Select("id", "user_id", "created_at", "model_name", "prompt_tokens", "quota", "token_id", "request_id", "other").
			Where("type = ? AND created_at BETWEEN ? AND ?", LogTypeConsume, from, min(from+outageLogStep-1, spec.Until)).
			Where(condition, pattern).Find(&logs).Error; err != nil {
			return nil, err
		}
		for i := range logs {
			log := &logs[i]
			var other struct {
				IsTask               bool   `json:"is_task"`
				BillingSource        string `json:"billing_source"`
				WalletQuotaDeducted  int64  `json:"wallet_quota_deducted"`
				SubscriptionId       int    `json:"subscription_id"`
				SubscriptionConsumed int64  `json:"subscription_consumed"`
			}
			_ = common.UnmarshalJsonStr(log.Other, &other)
			if log.UserId == 0 || other.BillingSource == "" && log.TokenId == 0 {
				continue // a channel test
			}
			charge := outageCharge{log: EmptyRefundLog{UserId: log.UserId, LogKey: emptyRefundLogKey(log.Id, log.RequestId), RequestId: log.RequestId,
				LogTime: log.CreatedAt, ModelName: log.ModelName, PromptTokens: log.PromptTokens}}
			switch quota := int64(max(log.Quota, 0)); {
			case other.IsTask:
				// Its log says neither who paid nor whether it was refunded.
				result.Tasks++
			case other.BillingSource == "free_group":
			case other.BillingSource == "subscription":
				charge.wallet = min(quota, max(other.WalletQuotaDeducted, 0))
				charge.subscription = min(quota-charge.wallet, max(other.SubscriptionConsumed, 0))
				charge.subscriptionId = other.SubscriptionId
			default:
				charge.wallet = quota
			}
			userCharges := charges[log.UserId]
			_, copied := seen[charge.log.LogKey]
			if charge.log.LogKey != "" && !copied && charge.wallet+charge.subscription > 0 {
				seen[charge.log.LogKey] = struct{}{}
				result.Models[log.ModelName]++
				userCharges = append(userCharges, charge)
			}
			charges[log.UserId] = userCharges
		}
	}
	return charges, nil
}

// outageLeftOut counts requests that payOutageRefund did not refund.
type outageLeftOut struct {
	compensatedBefore bool
	refundedBefore    int
	subscriptionOver  int
}

// payOutageRefund refunds charges to one user and adds the compensation, unless
// compensated is set or the user had one for a time that overlaps. Without apply
// it only returns what it would pay.
func payOutageRefund(spec OutageRefundSpec, userId int, charges []outageCharge, compensated bool, apply bool) (OutageRefund, outageLeftOut, error) {
	var refund OutageRefund
	var left outageLeftOut
	pay := func(tx *gorm.DB) error {
		now := common.GetTimestamp()
		refund = OutageRefund{UserId: userId, ModelPrefix: spec.ModelPrefix, WindowStart: spec.Since, WindowEnd: spec.Until, CreatedAt: now}
		left = outageLeftOut{}
		if apply {
			// First: no plain SELECT may run before this lock (bonus.go). Every
			// refund of the user waits for it, on every node.
			acct, err := lockBonusAccount(tx, userId)
			if err != nil {
				return err
			}
			if acct.DeletedAt.Valid {
				return gorm.ErrRecordNotFound
			}
		}
		if !compensated && spec.Bonus > 0 {
			var before int64
			if err := tx.Model(&OutageRefund{}).Where("user_id = ? AND bonus > 0 AND window_start <= ? AND window_end >= ?", userId, spec.Until, spec.Since).
				Count(&before).Error; err != nil {
				return err
			}
			if left.compensatedBefore = before > 0; !left.compensatedBefore {
				refund.Bonus = spec.Bonus
			}
		}

		logs := make([]EmptyRefundLog, len(charges))
		byKey := make(map[string]outageCharge, len(charges))
		for i, charge := range charges {
			logs[i], byKey[charge.log.LogKey] = charge.log, charge
		}
		logs, err := dropRefunded(tx, logs, map[string]struct{}{})
		if err != nil {
			return err
		}
		left.refundedBefore = len(charges) - len(logs)
		subscriptions := map[int]*UserSubscription{}
		returned := map[int]int64{}
		refunded := logs[:0]
		for _, log := range logs {
			charge := byKey[log.LogKey]
			if charge.subscription > 0 {
				sub, known := subscriptions[charge.subscriptionId]
				if !known {
					sub = &UserSubscription{}
					query := tx
					if apply {
						query = lockForUpdate(tx)
					}
					if err := query.Where("id = ? AND user_id = ?", charge.subscriptionId, userId).Limit(1).Find(sub).Error; err != nil {
						return err
					}
					subscriptions[charge.subscriptionId] = sub
				}
				// The usage it paid does not count any more.
				if sub.Id == 0 || sub.Status != "active" || sub.EndTime <= now || log.LogTime < sub.LastResetTime {
					left.subscriptionOver++
					charge.subscription = 0
				}
			}
			if log.Quota = charge.wallet + charge.subscription; log.Quota == 0 {
				continue
			}
			refund.Quota += charge.wallet
			refund.SubscriptionQuota += charge.subscription
			returned[charge.subscriptionId] += charge.subscription
			refunded = append(refunded, log)
		}
		refund.LogCount = len(refunded)
		if !apply {
			return nil
		}
		if refund.LogCount == 0 && refund.Bonus == 0 {
			return errNothingToCommit
		}

		if err := tx.Create(&refund).Error; err != nil {
			return err
		}
		for i := range refunded {
			refunded[i].RefundId = -refund.Id
		}
		if len(refunded) > 0 {
			if err := tx.CreateInBatches(refunded, emptyRefundBatchSize).Error; err != nil {
				return err
			}
		}
		for _, id := range slices.Sorted(maps.Keys(returned)) {
			if returned[id] > 0 {
				if _, err := addUserSubscriptionUsage(tx, id, -returned[id]); err != nil {
					return err
				}
			}
		}
		return addRefundQuotaTx(tx, userId, refund.Quota+refund.Bonus, refund.Quota+refund.SubscriptionQuota)
	}
	if !apply {
		err := pay(DB)
		return refund, left, err
	}
	if err := repeatTransaction(pay); err != nil {
		return OutageRefund{}, outageLeftOut{}, err
	}
	if refund.LogCount == 0 && refund.Bonus == 0 {
		return refund, left, nil
	}
	if err := cacheIncrUserQuota(userId, refund.Quota+refund.Bonus); err != nil {
		common.SysError(common.LogText("failed to sync the refund of user %d to the quota cache: %s", userId, err.Error()))
	}
	var content []*common.Message
	if refund.LogCount > 0 {
		content = append(content, common.NewMessage("Service problem: refunded the cost of {{count}} requests", map[string]any{"count": refund.LogCount}))
	}
	if refund.SubscriptionQuota > 0 {
		content = append(content, common.NewMessage("another {{quota}} went back to the subscription", map[string]any{"quota": logger.FormatQuota(int(refund.SubscriptionQuota))}))
	}
	if refund.Bonus > 0 {
		content = append(content, common.NewMessage("Compensation for the service problem: {{quota}}", map[string]any{"quota": logger.FormatQuota(int(refund.Bonus))}))
	}
	RecordTaskBillingLog(RecordTaskBillingLogParams{UserId: userId, LogType: LogTypeRefund, Content: content, Quota: int(refund.Quota + refund.Bonus), Other: NewLogOther()})
	return refund, left, nil
}
