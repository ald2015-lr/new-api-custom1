package model

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"gorm.io/gorm"
)

// inviteCommissionLogDelay is how long after its grant the log of a
// commission may be written, in seconds.
const inviteCommissionLogDelay = 60

var errInviteCommissionDryRun = errors.New("dry run")

// InviteCommissionRevocation is what RevokeInviteCommissions takes back from
// one inviter.
type InviteCommissionRevocation struct {
	InviterId   int
	Username    string
	Count       int   // commissions
	Quota       int64 // their sum
	FromInvite  int64 // taken from the invitation balance
	FromWallet  int64 // taken from the wallet, where the inviter moved them
	Uncollected int64 // already spent
	Logs        int   // the inviter's logs about them
	LogsMissing int   // paid commissions whose log was not found
}

// RevokeInviteCommissions takes back the commissions that the present rules
// would not pay: those of invited users who signed up before the commission's
// start time, and those of redemption codes that refund empty responses. The
// invitation balance pays first, then the wallet; neither goes below zero nor
// touches a bonus that expires, so what the inviter has spent stays
// uncollected. The inviter's logs about the commissions are deleted first: a
// run that stops halfway leaves the rest to the next one. Without apply it
// changes nothing and returns what it would do. A revoked commission is never
// taken back again.
func RevokeInviteCommissions(apply bool) ([]InviteCommissionRevocation, error) {
	commissions, err := revocableInviteCommissions()
	if err != nil {
		return nil, err
	}
	var revocations []InviteCommissionRevocation
	for len(commissions) > 0 {
		inviterId := commissions[0].InviterId
		count := slices.IndexFunc(commissions, func(commission InviteCommission) bool { return commission.InviterId != inviterId })
		if count < 0 {
			count = len(commissions)
		}
		logs, missing, err := deleteInviteCommissionLogs(inviterId, commissions[:count], apply)
		if err != nil {
			return revocations, err
		}
		revocation, err := revokeInviterCommissions(inviterId, commissions[:count], apply)
		if err != nil {
			return revocations, err
		}
		revocation.Logs, revocation.LogsMissing = logs, missing
		if revocation.Count > 0 {
			revocations = append(revocations, revocation)
		}
		commissions = commissions[count:]
	}
	return revocations, nil
}

// revocableInviteCommissions are the commissions to take back, by inviter.
func revocableInviteCommissions() ([]InviteCommission, error) {
	since := operation_setting.GetInviteCommissionSettings().Since
	var revocable []InviteCommission
	lastId := 0
	for {
		var commissions []InviteCommission
		if err := DB.Where("id > ? AND status IN ?", lastId, []string{InviteCommissionStatusPending, InviteCommissionStatusGranted}).
			Order("id").Limit(inviteCommissionBatchSize).Find(&commissions).Error; err != nil {
			return nil, err
		}
		if len(commissions) == 0 {
			break
		}
		lastId = commissions[len(commissions)-1].Id
		var inviteeIds, codeIds []int
		for _, commission := range commissions {
			inviteeIds = append(inviteeIds, commission.InviteeId)
			if commission.RefType == InviteCommissionRefRedemption {
				codeIds = append(codeIds, commission.RefId)
			}
		}
		var invitees []User
		if err := DB.Unscoped().Select("id", "created_at").Where("id IN ?", inviteeIds).Find(&invitees).Error; err != nil {
			return nil, err
		}
		signedUpAt := make(map[int]int64, len(invitees))
		for _, invitee := range invitees {
			signedUpAt[invitee.Id] = invitee.CreatedAt
		}
		refundCodes := make(map[int]bool)
		if len(codeIds) > 0 {
			var codes []Redemption
			if err := DB.Unscoped().Select("id", "name").Where("id IN ?", codeIds).Find(&codes).Error; err != nil {
				return nil, err
			}
			for _, code := range codes {
				refundCodes[code.Id] = strings.HasPrefix(code.Name, emptyRefundCodePrefix)
			}
		}
		for _, commission := range commissions {
			// A deleted account has no sign-up time left: it signed up before
			// it recharged.
			createdAt, known := signedUpAt[commission.InviteeId]
			if !known {
				createdAt = commission.CreatedAt
			}
			if createdAt < since || (commission.RefType == InviteCommissionRefRedemption && refundCodes[commission.RefId]) {
				revocable = append(revocable, commission)
			} else if !known {
				common.SysLog(common.LogText("the invited user %d of commission %d is deleted and may have signed up earlier: the commission stays", commission.InviteeId, commission.Id))
			}
		}
	}
	slices.SortStableFunc(revocable, func(a, b InviteCommission) int { return cmp.Compare(a.InviterId, b.InviterId) })
	return revocable, nil
}

// revokeInviterCommissions takes the commissions back in one transaction,
// which a dry run rolls back.
func revokeInviterCommissions(inviterId int, commissions []InviteCommission, apply bool) (InviteCommissionRevocation, error) {
	revocation := InviteCommissionRevocation{InviterId: inviterId}
	unbooked := unbookedWalletUsage(inviterId)
	err := DB.Transaction(func(tx *gorm.DB) error {
		revocation = InviteCommissionRevocation{InviterId: inviterId}
		inviter, err := lockBonusAccount(tx, inviterId)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		for _, commission := range commissions {
			// quota and status as read: a pending commission granted since, or
			// one another run took back, is left out.
			result := tx.Model(&InviteCommission{}).
				Where("id = ? AND status = ? AND quota = ?", commission.Id, commission.Status, commission.Quota).
				Updates(map[string]any{"status": InviteCommissionStatusRevoked, "quota": 0})
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected == 1 {
				revocation.Count++
				revocation.Quota += commission.Quota
			}
		}
		if inviter == nil {
			revocation.Uncollected = revocation.Quota
		} else if err := takeInviteCommissionsTx(tx, inviter, unbooked, &revocation); err != nil {
			return err
		}
		if !apply {
			return errInviteCommissionDryRun
		}
		return nil
	})
	if err != nil && !errors.Is(err, errInviteCommissionDryRun) {
		return revocation, err
	}
	if apply {
		syncRevokedWalletCache(inviterId, -revocation.FromWallet)
	}
	revocation.Username, _ = GetUsernameById(inviterId, false)
	return revocation, nil
}

// unbookedWalletUsage is the usage the running servers have taken from the
// user's cached balance but, with batch updates, not yet from the database.
// The cached number is read as it is: this process may not know the key that
// signs the cache.
func unbookedWalletUsage(userId int) int64 {
	if !common.RedisEnabled {
		return 0
	}
	cached, err := common.RDB.HGet(context.Background(), getUserCacheKey(userId), "Quota").Int64()
	if err != nil {
		return 0 // not cached
	}
	var quota int64
	if err := DB.Unscoped().Model(&User{}).Where("id = ?", userId).Select("quota").Scan(&quota).Error; err != nil {
		return 0
	}
	return max(quota-cached, 0)
}

// takeInviteCommissionsTx takes revocation.Quota out of the balances of the
// locked inviter: out of what is no expiring bonus, since a commission is
// ordinary balance and expiring bonuses are used first. unbooked is usage the
// wallet does not show yet.
func takeInviteCommissionsTx(tx *gorm.DB, inviter *bonusAccount, unbooked int64, revocation *InviteCommissionRevocation) error {
	if revocation.Quota == 0 {
		return nil
	}
	grants, err := activeBonusGrants(tx, inviter.Id, "")
	if err != nil {
		return err
	}
	var walletGrants []BonusGrant
	inviteBalance, walletBalance := inviter.AffQuota, inviter.Quota-unbooked
	for _, grant := range grants {
		if grant.Pool == BonusPoolWallet {
			walletGrants = append(walletGrants, grant)
			walletBalance -= grant.Remaining
		} else {
			inviteBalance -= grant.Remaining
		}
	}
	// Usage not settled yet has used up part of the wallet's bonuses.
	for _, used := range attributeBonusUsage(walletGrants, max(inviter.WalletSpentQuota-inviter.BonusSpentCursor, 0)+unbooked) {
		walletBalance += used
	}
	revocation.FromInvite = min(revocation.Quota, max(inviteBalance, 0))
	revocation.FromWallet = min(revocation.Quota-revocation.FromInvite, max(walletBalance, 0))
	revocation.Uncollected = revocation.Quota - revocation.FromInvite - revocation.FromWallet
	return tx.Unscoped().Model(&User{}).Where("id = ?", inviter.Id).Updates(map[string]any{
		"aff_quota":   gorm.Expr("aff_quota - ?", revocation.FromInvite),
		"aff_history": gorm.Expr("aff_history - ?", revocation.Quota),
		"quota":       gorm.Expr("quota - ?", revocation.FromWallet),
	}).Error
}

// ReturnOverdrawnInviteCommissions gives back what RevokeInviteCommissions
// took from a wallet that was already spent: usage of the running servers that
// reached the database only afterwards has made the wallet negative. The
// caller waits for the batch updates first.
func ReturnOverdrawnInviteCommissions(revocations []InviteCommissionRevocation) error {
	for i := range revocations {
		revocation := &revocations[i]
		if revocation.FromWallet == 0 {
			continue
		}
		var returned int64
		err := DB.Transaction(func(tx *gorm.DB) error {
			returned = 0
			inviter, err := lockBonusAccount(tx, revocation.InviterId)
			if err != nil {
				return err
			}
			if inviter.Quota >= 0 {
				return nil
			}
			returned = min(-inviter.Quota, revocation.FromWallet)
			return tx.Unscoped().Model(&User{}).Where("id = ?", inviter.Id).Update("quota", gorm.Expr("quota + ?", returned)).Error
		})
		if err != nil {
			return err
		}
		revocation.FromWallet -= returned
		revocation.Uncollected += returned
		syncRevokedWalletCache(revocation.InviterId, returned)
	}
	return nil
}

func syncRevokedWalletCache(userId int, delta int64) {
	if delta == 0 {
		return
	}
	if err := cacheIncrUserQuota(userId, delta); err != nil {
		common.SysError(common.LogText("failed to sync manual quota adjustment for user %d: %s", userId, err))
	}
}

// deleteInviteCommissionLogs deletes the inviter's logs about the granted ones
// of the commissions, or only looks for them, and returns how many it found
// and how many are missing. A log carries no commission id: it is the one with
// the commission's text, written right after its grant.
func deleteInviteCommissionLogs(inviterId int, commissions []InviteCommission, apply bool) (found, missing int, err error) {
	clickHouse := common.UsingLogDatabase(common.DatabaseTypeClickHouse)
	taken := make(map[string]bool)
	for _, commission := range commissions {
		if commission.Quota == 0 {
			continue
		}
		text := commission.logMessage(commission.Quota).Error()
		var logs []Log
		if err := LOG_DB.Model(&Log{}).Select("id", "request_id").
			Where("user_id = ? AND type = ? AND created_at BETWEEN ? AND ?", inviterId, LogTypeTopup, commission.GrantedAt, commission.GrantedAt+inviteCommissionLogDelay).
			Where("content IN ?", []string{text, text + ", " + inviteCommissionCappedKey}).
			Order("created_at, id, request_id").Find(&logs).Error; err != nil {
			return found, missing, err
		}
		// ClickHouse has no row ids: there the request id names the log.
		key := func(log Log) string {
			if clickHouse {
				return log.RequestId
			}
			return strconv.Itoa(log.Id)
		}
		i := slices.IndexFunc(logs, func(log Log) bool { return !taken[key(log)] })
		if i < 0 {
			missing++
			continue
		}
		taken[key(logs[i])] = true
		found++
		if !apply {
			continue
		}
		if clickHouse {
			err = LOG_DB.Exec("ALTER TABLE logs DELETE WHERE user_id = ? AND request_id = ? SETTINGS mutations_sync = 1", inviterId, logs[i].RequestId).Error
		} else {
			err = LOG_DB.Where("id = ?", logs[i].Id).Delete(&Log{}).Error
		}
		if err != nil {
			return found, missing, err
		}
	}
	return found, missing, nil
}
