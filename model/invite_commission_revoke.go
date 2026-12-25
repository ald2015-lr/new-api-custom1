package model

import (
	"cmp"
	"errors"
	"slices"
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
	Logs        int64 // the inviter's logs about them
}

// RevokeInviteCommissions takes back the commissions that the present rules
// would not pay: those of invited users who signed up before the commission's
// start time, and those of redemption codes that refund empty responses. The
// invitation balance pays first, then the wallet; neither goes below zero nor
// touches a bonus that expires, so what the inviter has spent stays
// uncollected. The inviter's logs about the commissions are deleted. Without
// apply it changes nothing and returns what it would do. A revoked commission
// is never taken back again.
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
		revocation, revoked, err := revokeInviterCommissions(inviterId, commissions[:count], apply)
		if err != nil {
			return revocations, err
		}
		if revocation.Logs, err = deleteInviteCommissionLogs(inviterId, revoked, apply); err != nil {
			return append(revocations, revocation), err
		}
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
			createdAt, known := signedUpAt[commission.InviteeId]
			if (known && createdAt < since) || (commission.RefType == InviteCommissionRefRedemption && refundCodes[commission.RefId]) {
				revocable = append(revocable, commission)
			}
		}
	}
	slices.SortStableFunc(revocable, func(a, b InviteCommission) int { return cmp.Compare(a.InviterId, b.InviterId) })
	return revocable, nil
}

// revokeInviterCommissions takes the commissions back in one transaction,
// which a dry run rolls back. It returns the granted commissions it revoked:
// another run may have been faster with some.
func revokeInviterCommissions(inviterId int, commissions []InviteCommission, apply bool) (InviteCommissionRevocation, []InviteCommission, error) {
	revocation := InviteCommissionRevocation{InviterId: inviterId}
	var revoked []InviteCommission
	err := DB.Transaction(func(tx *gorm.DB) error {
		revocation, revoked = InviteCommissionRevocation{InviterId: inviterId}, nil
		inviter, err := lockBonusAccount(tx, inviterId)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		for _, commission := range commissions {
			// quota and status as read: a pending commission granted since is
			// left to the next run.
			result := tx.Model(&InviteCommission{}).
				Where("id = ? AND status = ? AND quota = ?", commission.Id, commission.Status, commission.Quota).
				Updates(map[string]any{"status": InviteCommissionStatusRevoked, "quota": 0})
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != 1 {
				continue
			}
			revocation.Count++
			if commission.Quota > 0 {
				revocation.Quota += commission.Quota
				revoked = append(revoked, commission)
			}
		}
		if inviter == nil {
			revocation.Uncollected = revocation.Quota
		} else if err := takeInviteCommissionsTx(tx, inviter, &revocation); err != nil {
			return err
		}
		if !apply {
			return errInviteCommissionDryRun
		}
		return nil
	})
	if err != nil && !errors.Is(err, errInviteCommissionDryRun) {
		return InviteCommissionRevocation{InviterId: inviterId}, nil, err
	}
	if apply && revocation.FromWallet > 0 {
		if err := cacheIncrUserQuota(inviterId, -revocation.FromWallet); err != nil {
			common.SysError(common.LogText("failed to sync manual quota adjustment for user %d: %s", inviterId, err))
		}
	}
	username, _ := GetUsernameById(inviterId, false)
	revocation.Username = username
	return revocation, revoked, nil
}

// takeInviteCommissionsTx takes revocation.Quota out of the balances of the
// locked inviter: out of what is no expiring bonus, since a commission is
// ordinary balance and expiring bonuses are used first.
func takeInviteCommissionsTx(tx *gorm.DB, inviter *bonusAccount, revocation *InviteCommissionRevocation) error {
	if revocation.Quota == 0 {
		return nil
	}
	grants, err := activeBonusGrants(tx, inviter.Id, "")
	if err != nil {
		return err
	}
	var walletGrants []BonusGrant
	inviteBalance, walletBalance := inviter.AffQuota, inviter.Quota
	for _, grant := range grants {
		if grant.Pool == BonusPoolWallet {
			walletGrants = append(walletGrants, grant)
			walletBalance -= grant.Remaining
		} else {
			inviteBalance -= grant.Remaining
		}
	}
	// Usage not settled yet has used up part of the wallet's bonuses.
	for _, used := range attributeBonusUsage(walletGrants, max(inviter.WalletSpentQuota-inviter.BonusSpentCursor, 0)) {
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

// deleteInviteCommissionLogs deletes the inviter's logs about the revoked
// commissions, or only counts them, and returns how many. A log carries no
// commission id: it is the one with the commission's text, written right
// after its grant.
func deleteInviteCommissionLogs(inviterId int, commissions []InviteCommission, apply bool) (int64, error) {
	var found int64
	for _, commission := range commissions {
		text := commission.logMessage(commission.Quota).Error()
		texts := []string{text, text + ", " + inviteCommissionCappedKey}
		const match = "user_id = ? AND type = ? AND created_at BETWEEN ? AND ? AND content IN ?"
		args := []any{inviterId, LogTypeTopup, commission.GrantedAt, commission.GrantedAt + inviteCommissionLogDelay, texts}
		if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
			var count int64
			if err := LOG_DB.Model(&Log{}).Where(match, args...).Count(&count).Error; err != nil {
				return found, err
			}
			if count == 0 {
				continue
			}
			if apply {
				if err := LOG_DB.Exec("ALTER TABLE logs DELETE WHERE "+match+" SETTINGS mutations_sync = 1", args...).Error; err != nil {
					return found, err
				}
			}
			found += count
			continue
		}
		var ids []int
		if err := LOG_DB.Model(&Log{}).Where(match, args...).Order("id").Limit(1).Pluck("id", &ids).Error; err != nil {
			return found, err
		}
		if len(ids) == 0 {
			continue
		}
		if apply {
			if err := LOG_DB.Where("id IN ?", ids).Delete(&Log{}).Error; err != nil {
				return found, err
			}
		}
		found++
	}
	return found, nil
}
