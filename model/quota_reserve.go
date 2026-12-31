package model

import (
	"context"
	"errors"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

type cacheQuotaResult int

const (
	cacheQuotaInsufficient cacheQuotaResult = iota
	cacheQuotaOK
	cacheQuotaMiss
)

// A single Redis can serve both direct and batch writers. Only the batch
// writer knows when its queue has drained, so keep this marker for the
// lifetime of the counter. Neither marker creates a missing user hash.
const claimWalletCounter = `
redis.call('HSETNX', KEYS[1], 'QuotaGeneration', ARGV[4])
if ARGV[5] == '1' then
  redis.call('HSETNX', KEYS[1], 'BatchQuota', '1')
end
`

const userQuotaReserveScript = `
if tonumber(redis.call('HGET', KEYS[1], 'Id') or '0') ~= tonumber(ARGV[2])
  or tonumber(redis.call('HGET', KEYS[1], 'CacheSchema') or '0') ~= tonumber(ARGV[3])
  or redis.call('HEXISTS', KEYS[1], 'Quota') == 0 then
  return 'miss'
end
local quota = tonumber(redis.call('HGET', KEYS[1], 'Quota'))
if quota == nil or quota < tonumber(ARGV[1]) then
  return 'insufficient'
end
redis.call('HINCRBY', KEYS[1], 'Quota', -tonumber(ARGV[1]))
` + claimWalletCounter + `
return redis.call('HGET', KEYS[1], 'QuotaGeneration')`

const userQuotaDeltaScript = `
if tonumber(redis.call('HGET', KEYS[1], 'Id') or '0') ~= tonumber(ARGV[2])
  or tonumber(redis.call('HGET', KEYS[1], 'CacheSchema') or '0') ~= tonumber(ARGV[3])
  or redis.call('HEXISTS', KEYS[1], 'Quota') == 0 then
  return -1
end
redis.call('HINCRBY', KEYS[1], 'Quota', ARGV[1])
` + claimWalletCounter + `
return 1`

// Reload a stale direct-only balance from SQL. If this counter also
// includes queued changes, undo only the rejected reservation.
const rejectedWalletReservationScript = matchQuotaGeneration + `
if redis.call('HEXISTS', KEYS[1], 'BatchQuota') == 0 then
  return redis.call('DEL', KEYS[1])
end
` + userQuotaDeltaScript

const tokenQuotaReserveScript = `
if tonumber(redis.call('HGET', KEYS[1], 'Id') or '0') ~= tonumber(ARGV[2])
  or redis.call('HEXISTS', KEYS[1], 'RemainQuota') == 0
  or redis.call('HEXISTS', KEYS[1], 'UsedQuota') == 0 then
  return -1
end
local remain = tonumber(redis.call('HGET', KEYS[1], 'RemainQuota'))
if remain == nil or remain < tonumber(ARGV[1]) then
  return 0
end
redis.call('HINCRBY', KEYS[1], 'RemainQuota', -tonumber(ARGV[1]))
redis.call('HINCRBY', KEYS[1], 'UsedQuota', tonumber(ARGV[1]))
redis.call('HSET', KEYS[1], 'AccessedTime', ARGV[3])
return 1`

const tokenQuotaDeltaScript = `
if tonumber(redis.call('HGET', KEYS[1], 'Id') or '0') ~= tonumber(ARGV[2])
  or redis.call('HEXISTS', KEYS[1], 'RemainQuota') == 0
  or redis.call('HEXISTS', KEYS[1], 'UsedQuota') == 0 then
  return -1
end
redis.call('HINCRBY', KEYS[1], 'RemainQuota', tonumber(ARGV[1]))
redis.call('HINCRBY', KEYS[1], 'UsedQuota', -tonumber(ARGV[1]))
redis.call('HSET', KEYS[1], 'AccessedTime', ARGV[3])
return 1`

func quotaResultFromLua(result int, err error) (cacheQuotaResult, error) {
	if err != nil {
		return cacheQuotaMiss, err
	}
	switch result {
	case 1:
		return cacheQuotaOK, nil
	case 0:
		return cacheQuotaInsufficient, nil
	default:
		return cacheQuotaMiss, nil
	}
}

func cacheTryReserveUserQuota(userID int, amount int64) (cacheQuotaResult, string, error) {
	result, err := common.RDB.Eval(common.RedisWithFallback(context.Background()), userQuotaReserveScript,
		[]string{getUserCacheKey(userID)}, amount, userID, userCacheSchemaVersion, common.GetUUID(), common.BatchUpdateEnabled).Text()
	if err != nil || result == "miss" {
		return cacheQuotaMiss, "", err
	}
	if result == "insufficient" {
		return cacheQuotaInsufficient, "", nil
	}
	return cacheQuotaOK, result, nil
}

func cacheApplyUserQuotaDelta(userID int, delta int64) (cacheQuotaResult, error) {
	result, err := common.RDB.Eval(context.Background(), userQuotaDeltaScript,
		[]string{getUserCacheKey(userID)}, delta, userID, userCacheSchemaVersion, common.GetUUID(), common.BatchUpdateEnabled).Int()
	return quotaResultFromLua(result, err)
}

func cacheTryReserveTokenQuota(id int, key string, amount int64) (cacheQuotaResult, error) {
	result, err := common.RDB.Eval(common.RedisWithFallback(context.Background()), tokenQuotaReserveScript,
		[]string{getTokenCacheKey(key)}, amount, id, common.GetTimestamp()).Int()
	return quotaResultFromLua(result, err)
}

func cacheApplyTokenQuotaDelta(id int, key string, delta int64) (cacheQuotaResult, error) {
	result, err := common.RDB.Eval(context.Background(), tokenQuotaDeltaScript,
		[]string{getTokenCacheKey(key)}, delta, id, common.GetTimestamp()).Int()
	return quotaResultFromLua(result, err)
}

func persistTokenQuotaDelta(id int, delta int) error {
	if common.BatchUpdateEnabled {
		addNewRecord(BatchUpdateTypeTokenQuota, id, delta)
		return nil
	}
	return repeatTransaction(func(tx *gorm.DB) error {
		result := tx.Model(&Token{}).Where("id = ?", id).Updates(
			map[string]any{
				"remain_quota":  gorm.Expr("remain_quota + ?", delta),
				"used_quota":    gorm.Expr("used_quota - ?", delta),
				"accessed_time": common.GetTimestamp(),
			},
		)
		if result.Error == nil && result.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		return result.Error
	})
}

// reserveUserQuotaDB is a conditional wallet USAGE debit: the same statement
// raises the wallet usage counter and the last-use time (see DecreaseUserQuota).
func reserveUserQuotaDB(id int, quota int) (reserved bool, err error) {
	err = repeatTransaction(func(tx *gorm.DB) error {
		result := tx.Model(&User{}).
			Where("id = ? AND quota >= ?", id, quota).
			Updates(walletUsageDebitUpdates(quota))
		if reserved = result.RowsAffected == 1; result.Error == nil && !reserved {
			return errNothingToCommit
		}
		return result.Error
	})
	return reserved && err == nil, err
}

func reserveTokenQuotaDB(id int, quota int) (reserved bool, err error) {
	err = repeatTransaction(func(tx *gorm.DB) error {
		result := tx.Model(&Token{}).
			Where("id = ? AND remain_quota >= ?", id, quota).
			Updates(map[string]any{
				"remain_quota":  gorm.Expr("remain_quota - ?", quota),
				"used_quota":    gorm.Expr("used_quota + ?", quota),
				"accessed_time": common.GetTimestamp(),
			})
		if reserved = result.RowsAffected == 1; result.Error == nil && !reserved {
			return errNothingToCommit
		}
		return result.Error
	})
	return reserved && err == nil, err
}

// TryReserveUserQuota atomically checks and deducts a user's wallet quota.
// Batch mode trusts the live counter until flush. In direct mode another
// instance may already have charged the same wallet through a different Redis.
func TryReserveUserQuota(id int, quota int) (bool, error) {
	if quota < 0 {
		return false, errors.New("quota cannot be negative")
	}
	if quota == 0 {
		return true, nil
	}
	if !common.RedisEnabled {
		return reserveUserQuotaDB(id, quota)
	}

	result, generation, err := cacheTryReserveUserQuota(id, int64(quota))
	if err == nil && result == cacheQuotaMiss {
		if _, hydrateErr := GetUserCache(id); hydrateErr == nil {
			result, generation, err = cacheTryReserveUserQuota(id, int64(quota))
		}
	}
	if err != nil || result == cacheQuotaMiss {
		if err != nil && !errors.Is(err, common.ErrRedisPaused) {
			common.SysLog(common.LogText("user quota cache reserve unavailable, falling back to database: %s", err.Error()))
		}
		return reserveUserQuotaDB(id, quota)
	}
	if result == cacheQuotaInsufficient {
		return false, nil
	}
	if common.BatchUpdateEnabled {
		addWalletUsageDebitRecord(id, quota)
		return true, nil
	}

	reserved, err := reserveUserQuotaDB(id, quota)
	if reserved && err == nil {
		return true, nil
	}
	if err == nil {
		// Only a rejected UPDATE needs to distinguish a deleted user from
		// insufficient funds. Never refund the reservation into a newer hash.
		err = nothingWritten(DB.Select("id").Take(&User{}, "id = ?", id).Error)
	}
	script := matchQuotaGeneration + userQuotaDeltaScript
	if err == nil {
		script = rejectedWalletReservationScript
	}
	if cacheErr := common.RDB.Eval(context.Background(), script, []string{getUserCacheKey(id)},
		quota, id, userCacheSchemaVersion, generation).Err(); cacheErr != nil {
		common.SysError(common.LogText("failed to sync settlement for user %d: %s", id, cacheErr))
	}
	return false, err
}

// TryReserveTokenQuota atomically checks and deducts a token quota. Unlimited
// tokens skip the balance check but still update remain/used accounting.
func TryReserveTokenQuota(id int, key string, quota int, unlimited bool) (bool, error) {
	if quota < 0 {
		return false, errors.New("quota cannot be negative")
	}
	if quota == 0 {
		return true, nil
	}
	if unlimited {
		return true, DecreaseTokenQuota(id, key, quota)
	}
	if !common.RedisEnabled {
		return reserveTokenQuotaDB(id, quota)
	}

	result, err := cacheTryReserveTokenQuota(id, key, int64(quota))
	if err == nil && result == cacheQuotaMiss {
		if _, hydrateErr := GetTokenByKey(key, true); hydrateErr == nil {
			result, err = cacheTryReserveTokenQuota(id, key, int64(quota))
		}
	}
	if err != nil || result == cacheQuotaMiss {
		if err != nil && !errors.Is(err, common.ErrRedisPaused) {
			common.SysLog(common.LogText("token quota cache reserve unavailable, falling back to database: %s", err.Error()))
		}
		return reserveTokenQuotaDB(id, quota)
	}
	if result == cacheQuotaInsufficient {
		return false, nil
	}
	if err = persistTokenQuotaDelta(id, -quota); err != nil {
		compensated, compensateErr := cacheApplyTokenQuotaDelta(id, key, int64(quota))
		if compensateErr != nil || compensated != cacheQuotaOK {
			common.SysError(common.LogText("failed to compensate reserved token quota: result=%d error=%v", compensated, compensateErr))
		}
		return false, err
	}
	return true, nil
}
