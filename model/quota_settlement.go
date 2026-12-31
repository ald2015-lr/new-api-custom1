package model

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/go-redis/redis/v8"
	"gorm.io/gorm"
)

// A COMMIT without an answer may have reached the server. Replaying the delta
// could charge twice even though all writes were part of the same transaction.
var ErrSettlementCommitUnknown = errors.New("quota settlement commit outcome unknown")

// SettlementToken identifies the token charged alongside the funding source.
// Playground requests have no token.
type SettlementToken struct {
	ID  int
	Key string
}

// QuotaGeneration belongs to the live counters, not to a request. Concurrent
// settlements share it. Expiry and rehydration from SQL start a new generation.
// HSETNX never runs on a missing hash, and metadata refreshes leave it intact.
const quotaGenerationScript = `
if redis.call('HEXISTS', KEYS[1], ARGV[1]) == 0 then
  return ''
end
redis.call('HSETNX', KEYS[1], 'QuotaGeneration', ARGV[2])
return redis.call('HGET', KEYS[1], 'QuotaGeneration')`

const matchQuotaGeneration = `
if redis.call('HGET', KEYS[1], 'QuotaGeneration') ~= ARGV[4] then
  return -1
end
`

// A cache fill racing COMMIT may have read either side of the transaction.
// Discard only an untouched snapshot. Reservations and live deltas,
// including queued batch charges, claim a generation atomically.
const settleWalletCacheScript = `
if redis.call('HEXISTS', KEYS[1], 'QuotaGeneration') == 0 then
  if redis.call('HEXISTS', KEYS[1], 'Quota') == 1 then
    redis.call('DEL', KEYS[1])
  end
  return -1
end
` + matchQuotaGeneration + userQuotaDeltaScript

// A nil wallet generation skips Redis (disabled or unavailable). An empty
// generation is a confirmed miss that can race a refill before COMMIT.
func settlementCacheGenerations(walletID int, token *SettlementToken) (*string, string) {
	if !common.RedisEnabled || (walletID == 0 && token == nil) {
		return nil, ""
	}
	// Both rows may be locked until COMMIT. Bound this single Redis round trip,
	// and leave it out while Redis does not answer: the requests of a user wait
	// for his row one after the other.
	ctx, cancel := context.WithTimeout(common.RedisWithFallback(context.Background()), 250*time.Millisecond)
	defer cancel()
	var wallet, tokenHash *redis.Cmd
	_, err := common.RDB.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		if walletID > 0 {
			wallet = pipe.Eval(ctx, quotaGenerationScript, []string{getUserCacheKey(walletID)}, "Quota", common.GetUUID())
		}
		if token != nil {
			tokenHash = pipe.Eval(ctx, quotaGenerationScript, []string{getTokenCacheKey(token.Key)}, "RemainQuota", common.GetUUID())
		}
		return nil
	})
	if err != nil && !errors.Is(err, common.ErrRedisPaused) {
		common.SysError(common.LogText("failed to identify quota cache generations: %s", err))
	}
	var userGeneration *string
	var tokenGeneration string
	if wallet != nil {
		if generation, err := wallet.Text(); err == nil {
			userGeneration = &generation
		}
	}
	if tokenHash != nil {
		tokenGeneration, _ = tokenHash.Text()
	}
	return userGeneration, tokenGeneration
}

// settlementTransaction is repeatTransaction with an error of its own for a
// COMMIT without an answer.
func settlementTransaction(apply func(*gorm.DB) error) error {
	err := repeatTransaction(apply)
	if IsWriteResultUnknown(err) {
		return fmt.Errorf("%w: %w", ErrSettlementCommitUnknown, err)
	}
	return err
}

// quotaSettlement is the difference between what a request has paid so far and
// what it costs. Its amounts are charges; negative ones are given back.
type quotaSettlement struct {
	userID       int
	wallet       int64
	chargedAt    int64                   // of what the wallet gets back, see RefundUserQuota
	subscription func(tx *gorm.DB) error // nil without one; may still set wallet
	token        *SettlementToken
	total        int64 // of both payers, for the token

	// subscriptionUnknown logs that the result of subscription is unknown when
	// the rest is settled nevertheless.
	subscriptionUnknown func(err error)
}

// SettleWalletQuota charges the full difference, including wallet arrears.
// chargedAt dates the charge that a negative one gives back, see RefundUserQuota.
func SettleWalletQuota(userID, delta int, token *SettlementToken, chargedAt int64) error {
	if delta == 0 {
		return nil
	}
	if delta < -common.MaxWalletQuota {
		return ErrWalletQuotaLimitExceeded
	}
	if userID <= 0 {
		return errors.New("invalid wallet settlement")
	}
	return (&quotaSettlement{userID: userID, wallet: int64(delta), chargedAt: chargedAt, token: token, total: int64(delta)}).commit()
}

// SubscriptionPayer is a request or task that a subscription has paid.
type SubscriptionPayer struct {
	Reference          string // names it in the logs
	UserID             int
	SubscriptionID     int
	ReservedFromWallet int64 // the part the wallet paid when the subscription had no room
	ChargedAt          int64 // of that part, see RefundUserQuota
}

// Settle settles delta. A charge fills the subscription up; the rest is for the
// wallet, which may go negative as in SettleWalletQuota, when the plans of the
// user allow that, and stays uncharged otherwise, which a log line tells. What is
// given back goes to the wallet first, because that was reserved last. The token
// accounts for all of delta. It returns what the subscription and the wallet were
// charged; with an error neither was, unless it is ErrSettlementCommitUnknown.
func (p SubscriptionPayer) Settle(delta int64, token *SettlementToken) (toSubscription, toWallet int64, err error) {
	if p.SubscriptionID <= 0 {
		return 0, 0, errors.New("invalid userSubscriptionId")
	}
	if delta == 0 {
		return 0, 0, nil
	}
	s := &quotaSettlement{userID: p.UserID, chargedAt: p.ChargedAt, token: token, total: delta}
	s.subscriptionUnknown = func(err error) {
		common.SysError(common.LogText("subscription %d of user %d ran out at the settlement of %s, it is not known whether its last %d quota were charged, please check: %s", p.SubscriptionID, p.UserID, p.Reference, toSubscription, err.Error()))
	}
	if delta < 0 {
		s.wallet = -min(-delta, p.ReservedFromWallet)
		if toSubscription = delta - s.wallet; toSubscription != 0 {
			s.subscription = func(tx *gorm.DB) error {
				if changed, err := addUserSubscriptionUsage(tx, p.SubscriptionID, toSubscription); err != nil || changed {
					return err
				}
				return postConsumeUserSubscriptionDeltaTx(tx, p.SubscriptionID, toSubscription)
			}
		}
		err = s.commit()
		return toSubscription, s.wallet, err
	}

	// Mostly there is room for all of it. Then the row of the subscription is
	// locked for no longer than the rest of the transaction takes.
	toSubscription = delta
	s.subscription = func(tx *gorm.DB) error {
		changed, err := addUserSubscriptionUsage(tx, p.SubscriptionID, delta)
		if err == nil && !changed {
			return ErrSubscriptionTotalExceeded
		}
		return err
	}
	if err = s.commit(); !errors.Is(err, ErrSubscriptionTotalExceeded) {
		return toSubscription, 0, err
	}

	overflow, overflowErr := UserActiveSubscriptionsAllowWalletOverflow(p.UserID)
	s.subscription = func(tx *gorm.DB) (err error) {
		if toSubscription, err = settleUserSubscriptionTx(tx, p.SubscriptionID, delta); err != nil {
			return err
		}
		if s.wallet = 0; overflow {
			s.wallet = delta - toSubscription
		}
		if toSubscription == 0 {
			return errNothingToCommit
		}
		return nil
	}
	if err = s.commit(); err != nil {
		return toSubscription, s.wallet, err
	}
	if uncharged := delta - toSubscription - s.wallet; uncharged > 0 {
		if overflowErr != nil {
			common.SysError(common.LogText("subscription %d of user %d ran out at the settlement of %s, %d quota not charged: %s", p.SubscriptionID, p.UserID, p.Reference, uncharged, overflowErr.Error()))
		} else {
			common.SysLog(common.LogText("subscription %d of user %d ran out at the settlement of %s, %d quota not charged because its plan does not allow wallet overflow", p.SubscriptionID, p.UserID, p.Reference, uncharged))
		}
	}
	return toSubscription, s.wallet, nil
}

// commit changes the payers and the token in one transaction, and their cached
// balances after it.
func (s *quotaSettlement) commit() error {
	if s.token != nil && (s.token.ID <= 0 || s.total < -common.MaxQuota || s.total > common.MaxQuota) {
		return errors.New("invalid token settlement")
	}
	if common.BatchUpdateEnabled {
		return s.queue()
	}

	var userGeneration *string
	var tokenGeneration string
	for attempt := range 2 {
		tokenWriteFailed := false
		err := settlementTransaction(func(tx *gorm.DB) error {
			tokenWriteFailed = false
			if s.subscription != nil {
				if err := s.subscription(tx); err != nil && !errors.Is(err, errNothingToCommit) {
					return err
				}
			}
			if err := s.changeWallet(tx); err != nil {
				return err
			}
			walletID := s.userID
			if s.wallet == 0 {
				walletID = 0
			}
			if s.token != nil {
				// Soft deletion during an in-flight request must not cancel its
				// charge. This update leaves the deletion marker intact.
				if err := changeTokenQuotaTx(tx.Unscoped(), s.token.ID, -int(s.total)); err != nil {
					tokenWriteFailed = true
					return err
				}
			}
			userGeneration, tokenGeneration = settlementCacheGenerations(walletID, s.token)
			return nil
		})
		if err == nil {
			break
		}
		// The relay normally calls Settle just once. Retry a failed token
		// write once, only when COMMIT was never attempted.
		if tokenWriteFailed && attempt == 0 {
			time.Sleep(50 * time.Millisecond)
			continue
		}
		return err
	}

	// Apply a delta only to the same live counters. Never replace a balance
	// that may include reservations from other requests or other instances.
	syncChargedQuotaCache(func() {
		ctx := context.Background()
		if userGeneration != nil {
			if err := common.RDB.Eval(ctx, settleWalletCacheScript,
				[]string{getUserCacheKey(s.userID)}, -s.wallet, s.userID, userCacheSchemaVersion, *userGeneration).Err(); err != nil {
				common.SysError(common.LogText("failed to sync settlement for user %d: %s", s.userID, err))
			}
		}
		if tokenGeneration != "" {
			if err := common.RDB.Eval(ctx, matchQuotaGeneration+tokenQuotaDeltaScript,
				[]string{getTokenCacheKey(s.token.Key)}, -s.total, s.token.ID, common.GetTimestamp(), tokenGeneration).Err(); err != nil {
				common.SysError(common.LogText("failed to sync settlement for token %d: %s", s.token.ID, err))
			}
		}
	})
	return nil
}

// changeWallet books the wallet part like DecreaseUserQuota and RefundUserQuota.
func (s *quotaSettlement) changeWallet(tx *gorm.DB) error {
	if s.wallet == 0 {
		return nil
	}
	if s.wallet > 0 {
		result := tx.Model(&User{}).Where("id = ?", s.userID).Updates(walletUsageDebitUpdates(int(s.wallet)))
		if result.Error == nil && result.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		return result.Error
	}
	done, err := refundUnsettledChargeTx(tx, s.userID, int(-s.wallet), s.chargedAt)
	if err == nil && !done {
		err = refundSettledChargeTx(tx, s.userID, int(-s.wallet), s.chargedAt)
	}
	return err
}

// queue is commit for the batch mode. The queues do not hold subscriptions: that
// part is written first and by itself. An instance owns only its own queue and
// must never reconstruct a Redis balance from it.
func (s *quotaSettlement) queue() error {
	if s.subscription != nil {
		if err := settlementTransaction(s.subscription); err != nil {
			// Whatever became of this part, that of the wallet is due.
			if s.wallet == 0 || !errors.Is(err, ErrSettlementCommitUnknown) {
				return err
			}
			s.subscriptionUnknown(err)
		}
	}
	switch {
	case s.wallet > 0:
		addWalletUsageDebitRecord(s.userID, int(s.wallet))
	case s.wallet < 0 && s.chargedAt > 0:
		addWalletRefundRecord(s.userID, int(-s.wallet), s.chargedAt)
	case s.wallet < 0:
		addNewRecord(BatchUpdateTypeUserQuota, s.userID, int(-s.wallet))
	}
	if s.token != nil {
		addNewRecord(BatchUpdateTypeTokenQuota, s.token.ID, -int(s.total))
	}
	syncChargedQuotaCache(func() {
		if s.wallet != 0 {
			if err := cacheDecrUserQuota(s.userID, s.wallet); err != nil {
				common.SysError(common.LogText("failed to sync settlement for user %d: %s", s.userID, err))
			}
		}
		if s.token != nil {
			if _, err := cacheApplyTokenQuotaDelta(s.token.ID, s.token.Key, -s.total); err != nil {
				common.SysError(common.LogText("failed to sync settlement for token %d: %s", s.token.ID, err))
			}
		}
	})
	return nil
}
