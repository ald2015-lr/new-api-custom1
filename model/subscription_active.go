package model

import (
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/samber/hot"
)

// Every request of a user with the default billing preference asks whether the
// user has an active subscription. The answer is kept in this process as long
// as the user cache keeps the balance, so that a user who is active needs no
// database before the request goes upstream. This node forgets it when it
// changes a subscription of the user; another node may answer from before the
// change until it is activeSubscriptionTTL old. A charge looks at the
// subscriptions themselves, and a request is refused for want of balance only
// after QueryActiveUserSubscription.
const (
	activeSubscriptionTTL = 30 * time.Second
	// activeSubscriptionRefreshAge is when a request that uses the answer has
	// it asked again in the background.
	activeSubscriptionRefreshAge = 15 * time.Second
	activeSubscriptionCapacity   = 50_000
)

type activeSubscription struct {
	active     bool
	checkedAt  time.Time
	validUntil time.Time // never after the nearest end of a subscription
	refreshing atomic.Bool
}

var (
	activeSubscriptions = sync.OnceValue(func() *hot.HotCache[int, *activeSubscription] {
		return hot.NewHotCache[int, *activeSubscription](hot.LRU, activeSubscriptionCapacity).
			WithTTL(activeSubscriptionTTL).WithJanitor().Build()
	})
	// activeSubscriptionChanges counts the changes on this node. An answer read
	// from the database before a change must not be kept after it.
	activeSubscriptionMu      sync.Mutex
	activeSubscriptionChanges int64
)

// HasActiveUserSubscription returns whether the user has any active subscription.
// This is a lightweight existence check to avoid heavy pre-consume transactions.
func HasActiveUserSubscription(userId int) (bool, error) {
	if userId <= 0 {
		return false, errors.New("invalid userId")
	}
	now := time.Now()
	known, found, _ := activeSubscriptions().Get(userId)
	if !found || !now.Before(known.validUntil) {
		return QueryActiveUserSubscription(userId)
	}
	if now.Sub(known.checkedAt) > activeSubscriptionRefreshAge && known.refreshing.CompareAndSwap(false, true) {
		go func() {
			if _, err := QueryActiveUserSubscription(userId); err != nil {
				common.SysLog(common.LogText("failed to refresh whether user %d has a subscription: %v", userId, err))
				known.refreshing.Store(false)
			}
		}()
	}
	return known.active, nil
}

// QueryActiveUserSubscription is HasActiveUserSubscription with an answer from
// the database, never one from memory.
func QueryActiveUserSubscription(userId int) (bool, error) {
	activeSubscriptionMu.Lock()
	changes := activeSubscriptionChanges
	activeSubscriptionMu.Unlock()
	now := time.Now()
	var found struct {
		Subscriptions int64
		NearestEnd    int64
	}
	if err := DB.Model(&UserSubscription{}).
		Select("COUNT(*) AS subscriptions, COALESCE(MIN(end_time), 0) AS nearest_end").
		Where("user_id = ? AND status = ? AND end_time > ?", userId, "active", now.Unix()).
		Scan(&found).Error; err != nil {
		return false, err
	}
	answer := &activeSubscription{active: found.Subscriptions > 0, checkedAt: now, validUntil: now.Add(activeSubscriptionTTL)}
	if end := time.Unix(found.NearestEnd, 0); answer.active && end.Before(answer.validUntil) {
		answer.validUntil = end
	}
	activeSubscriptionMu.Lock()
	defer activeSubscriptionMu.Unlock()
	if changes == activeSubscriptionChanges {
		activeSubscriptions().Set(userId, answer)
	}
	return answer.active, nil
}

// forgetActiveSubscriptions makes this node ask the database again after it
// changed subscriptions of the users.
func forgetActiveSubscriptions(userIds ...int) {
	activeSubscriptionMu.Lock()
	defer activeSubscriptionMu.Unlock()
	activeSubscriptionChanges++
	activeSubscriptions().DeleteMany(userIds)
}
