package model

import (
	"errors"
	"strconv"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	InviteCommissionStatusPending = "pending"
	InviteCommissionStatusGranted = "granted"
	// InviteCommissionStatusVoid: the inviter's account no longer exists.
	InviteCommissionStatusVoid = "void"
	// InviteCommissionStatusRevoked: taken back by RevokeInviteCommissions.
	InviteCommissionStatusRevoked = "revoked"

	InviteCommissionRefTopUp        = "topup"        // top_ups.id
	InviteCommissionRefSubscription = "subscription" // subscription_orders.id
	InviteCommissionRefRedemption   = "redemption"   // redemptions.id

	inviteCommissionBatchSize = 500

	inviteCommissionCappedKey = "The commission cap was reached"
)

var errInviteCommissionNotPending = errors.New("invite commission is no longer pending")

// InviteCommission is the inviter's share of one recharge of an invited user.
// The row is written pending in the transaction that settles the recharge, so
// a node that stops right after it cannot lose the commission, and granted to the invitation balance
// right after the commit; the master node grants the rows a crash left
// pending. The rate is the one at the recharge, the cap the one at the grant.
// A commission never expires.
type InviteCommission struct {
	Id        int    `json:"id" gorm:"primaryKey;autoIncrement"`
	InviterId int    `json:"inviter_id" gorm:"not null;index:idx_invite_commissions_inviter_invitee,priority:1"`
	InviteeId int    `json:"invitee_id" gorm:"not null;index:idx_invite_commissions_inviter_invitee,priority:2;index:idx_invite_commissions_status_invitee,priority:2"`
	RefType   string `json:"ref_type" gorm:"type:varchar(16);not null;uniqueIndex:idx_invite_commissions_ref,priority:1"`
	RefId     int    `json:"ref_id" gorm:"not null;uniqueIndex:idx_invite_commissions_ref,priority:2"`
	BaseQuota int64  `json:"base_quota" gorm:"type:bigint;not null"` // the recharge the rate applies to
	RateBp    int    `json:"rate_bp" gorm:"not null"`
	Quota     int64  `json:"quota" gorm:"type:bigint;not null;default:0"` // what the inviter got, after the cap
	Status    string `json:"status" gorm:"type:varchar(16);not null;index:idx_invite_commissions_status_invitee,priority:1"`
	CreatedAt int64  `json:"created_at" gorm:"type:bigint;not null"`
	GrantedAt int64  `json:"granted_at" gorm:"type:bigint;not null;default:0"`
}

func (InviteCommission) TableName() string {
	return "invite_commissions"
}

// uncappedQuota is the commission before the cap, rounded down. The base is
// split so that the product stays exact for every base a wallet can hold.
func (commission *InviteCommission) uncappedQuota() int64 {
	rateBp := int64(commission.RateBp)
	return commission.BaseQuota/10000*rateBp + commission.BaseQuota%10000*rateBp/10000
}

// InitInviteCommissionSince stores the time of the first start with this
// setting as the one from which newly invited users pay a commission, so the
// users invited before do not. A stored value, 0 (all invited users) included,
// is never changed. The master node runs it before the options are loaded.
func InitInviteCommissionSince() error {
	option := Option{Key: operation_setting.InviteCommissionSinceKey, Value: strconv.FormatInt(common.GetTimestamp(), 10)}
	return DB.Clauses(clause.OnConflict{DoNothing: true}).Create(&option).Error
}

// logMessage is the line of the inviter's log about the commission.
func (commission *InviteCommission) logMessage(quota int64) *common.Message {
	key := "Commission from a top-up of an invited user: {{quota}}"
	switch commission.RefType {
	case InviteCommissionRefSubscription:
		key = "Commission from a subscription of an invited user: {{quota}}"
	case InviteCommissionRefRedemption:
		key = "Commission from a redemption code of an invited user: {{quota}}"
	}
	return common.NewMessage(key, map[string]any{"quota": logger.FormatQuota(int(quota))})
}

// recordInviteCommissionTx records the pending commission of a recharge worth
// baseQuota in the transaction that settles it. It is the transaction's last
// step: its plain read must not come before a settlement's row locks.
//
// A recharge never fails over its commission, for example on a node upgraded
// before the master created the table: the write is undone to a savepoint and
// logged, and the recharge stands without a commission. Only when the database
// has ended the whole transaction is the recharge settled again: a MySQL
// deadlock takes the savepoint with it and the error is returned here, and a
// lost connection fails the commit.
func recordInviteCommissionTx(tx *gorm.DB, inviteeId int, refType string, refId int, baseQuota int64) error {
	settings := operation_setting.GetInviteCommissionSettings()
	if settings.RateBp <= 0 || baseQuota <= 0 {
		return nil
	}
	const savepoint = "invite_commission"
	if err := tx.SavePoint(savepoint).Error; err != nil {
		return err
	}
	err := insertPendingInviteCommission(tx, inviteeId, refType, refId, baseQuota, settings)
	if err == nil {
		return nil
	}
	if rollbackErr := tx.RollbackTo(savepoint).Error; rollbackErr != nil {
		return err
	}
	common.SysError(common.LogText("the recharge %s %d of user %d pays no invite commission: %s", refType, refId, inviteeId, err.Error()))
	return nil
}

// insertPendingInviteCommission writes nothing for a user without an inviter,
// for one who signed up before the commission's start time (an account from
// before users.created_at existed reads as 0) and for a commission below one
// quota.
func insertPendingInviteCommission(tx *gorm.DB, inviteeId int, refType string, refId int, baseQuota int64, settings operation_setting.InviteCommissionSettings) error {
	var invitee User
	if err := tx.Select("inviter_id", "created_at").Where("id = ?", inviteeId).Take(&invitee).Error; err != nil {
		return err
	}
	if invitee.InviterId == 0 || invitee.InviterId == inviteeId || invitee.CreatedAt < settings.Since {
		return nil
	}
	commission := InviteCommission{
		InviterId: invitee.InviterId,
		InviteeId: inviteeId,
		RefType:   refType,
		RefId:     refId,
		BaseQuota: baseQuota,
		RateBp:    settings.RateBp,
		Status:    InviteCommissionStatusPending,
		CreatedAt: common.GetTimestamp(),
	}
	if commission.uncappedQuota() <= 0 {
		return nil
	}
	return tx.Create(&commission).Error
}

// grantInviteeCommissions grants the pending commissions of an invited user's
// recharges, right after one was committed. The recharge itself stands
// whatever happens here; a failure is logged and the master node tries again.
func grantInviteeCommissions(inviteeId int) {
	if _, err := grantPendingInviteCommissions(inviteeId); err != nil {
		common.SysError(common.LogText("failed to grant the invite commissions of user %d: %s", inviteeId, err.Error()))
	}
}

// GrantPendingInviteCommissions grants every commission still pending: those
// whose node stopped between the recharge and the grant, and those recorded
// while the payment compliance was not confirmed. It returns how many were
// granted.
func GrantPendingInviteCommissions() (int, error) {
	return grantPendingInviteCommissions(0)
}

// grantPendingInviteCommissions grants the pending commissions of one invited
// user, or of all of them (inviteeId 0).
func grantPendingInviteCommissions(inviteeId int) (int, error) {
	if !operation_setting.IsPaymentComplianceConfirmed() {
		return 0, nil
	}
	granted, lastId := 0, 0
	for {
		query := DB.Where("status = ? AND id > ?", InviteCommissionStatusPending, lastId)
		if inviteeId != 0 {
			query = query.Where("invitee_id = ?", inviteeId)
		}
		var commissions []InviteCommission
		if err := query.Order("id").Limit(inviteCommissionBatchSize).Find(&commissions).Error; err != nil {
			return granted, err
		}
		for i := range commissions {
			ok, err := grantInviteCommission(&commissions[i])
			if err != nil {
				common.SysError(common.LogText("failed to grant the invite commissions of user %d: %s", commissions[i].InviteeId, err.Error()))
			}
			if ok {
				granted++
			}
		}
		if len(commissions) < inviteCommissionBatchSize {
			return granted, nil
		}
		lastId = commissions[len(commissions)-1].Id
	}
}

// grantInviteCommission credits a pending commission to the inviter's
// invitation balance, once, whichever node gets to it first. The inviter's row
// lock serializes the grants of one inviter, so concurrent recharges cannot
// pass the cap together. It reports whether this call credited anything.
func grantInviteCommission(commission *InviteCommission) (bool, error) {
	settings := operation_setting.GetInviteCommissionSettings()
	uncapped := commission.uncappedQuota()
	quota := uncapped
	err := DB.Transaction(func(tx *gorm.DB) error {
		inviter, err := lockBonusAccount(tx, commission.InviterId)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		now := common.GetTimestamp()
		status := InviteCommissionStatusGranted
		if inviter == nil || inviter.DeletedAt.Valid {
			status, quota = InviteCommissionStatusVoid, 0
		} else if settings.CapQuota > 0 {
			var paid int64
			if settings.CapScope != operation_setting.InviteCommissionCapPerRecharge {
				query := tx.Model(&InviteCommission{}).Where("inviter_id = ?", commission.InviterId)
				if settings.CapScope == operation_setting.InviteCommissionCapPerInvitee {
					query = query.Where("invitee_id = ?", commission.InviteeId)
				}
				if err := query.Select("COALESCE(SUM(quota), 0)").Scan(&paid).Error; err != nil {
					return err
				}
			}
			quota = min(uncapped, max(settings.CapQuota-paid, 0))
		}
		result := tx.Model(&InviteCommission{}).
			Where("id = ? AND status = ?", commission.Id, InviteCommissionStatusPending).
			Updates(map[string]any{"status": status, "quota": quota, "granted_at": now})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return errInviteCommissionNotPending
		}
		if quota <= 0 {
			return nil
		}
		// ExpireDays 0: the commission is ordinary invitation balance.
		_, err = grantAffBonusTx(tx, inviter, bonusGrantSpec{Amount: quota}, now)
		return err
	})
	if errors.Is(err, errInviteCommissionNotPending) {
		return false, nil
	}
	if err != nil || quota <= 0 {
		return false, err
	}
	content := []*common.Message{commission.logMessage(quota)}
	if quota < uncapped {
		content = append(content, common.NewMessage(inviteCommissionCappedKey))
	}
	// A top-up log: the amount tells what the invited user recharged, so it is
	// hidden, like every recharge, from administrators without billing:read.
	RecordLog(commission.InviterId, LogTypeTopup, content...)
	return true, nil
}

// inviteCommissionEarned is what a user got from invite commissions so far.
func inviteCommissionEarned(inviterId int) (int64, error) {
	var earned int64
	err := DB.Model(&InviteCommission{}).Where("inviter_id = ?", inviterId).Select("COALESCE(SUM(quota), 0)").Scan(&earned).Error
	return earned, err
}
