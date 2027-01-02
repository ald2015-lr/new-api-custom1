package model

import (
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// The commission follows every kind of recharge exactly once, keeps to its
// cap, and survives a node that stops between the recharge and the grant, on
// every database.
func TestInviteCommission(t *testing.T) {
	const unit = 500_000
	models := []any{&User{}, &TopUp{}, &Redemption{}, &SubscriptionPlan{}, &SubscriptionOrder{}, &UserSubscription{}, &BonusGrant{}, &InviteReward{}, &InviteCommission{}}
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			setupBonusTest(t)
			if dialect == "sqlite" {
				// A file with the server's DSN parameters: a subscription's
				// settlement also reads outside its transaction, which needs a
				// second connection, and concurrent writers queue as in production.
				_, params, _ := strings.Cut(common.SQLitePath, "?")
				db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "commission.db")+"?"+params), &gorm.Config{})
				require.NoError(t, err)
				require.NoError(t, db.AutoMigrate(models...))
				previousDB := DB
				DB = db
				t.Cleanup(func() {
					DB = previousDB
					sqlDB, err := db.DB()
					require.NoError(t, err)
					assert.NoError(t, sqlDB.Close())
				})
			} else {
				sqlDB, err := useInviteTestDatabase(t, dialect, "invite_commission_test_", models...).DB()
				require.NoError(t, err)
				sqlDB.SetMaxOpenConns(8)
			}
			names := 0
			setup := func(t *testing.T, settings operation_setting.InviteCommissionSettings) (User, User) {
				t.Helper()
				for _, table := range models {
					require.NoError(t, DB.Session(&gorm.Session{AllowGlobalUpdate: true}).Unscoped().Delete(table).Error)
				}
				require.NoError(t, LOG_DB.Exec("DELETE FROM logs").Error)
				operation_setting.SetInviteCommissionSettings(settings)
				inviter := createReserveTestUser(t, 0)
				invitee := createReserveTestUser(t, 0)
				require.NoError(t, DB.Model(&User{}).Where("id = ?", invitee.Id).Update("inviter_id", inviter.Id).Error)
				return inviter, invitee
			}
			rate := func(bp int) operation_setting.InviteCommissionSettings {
				return operation_setting.InviteCommissionSettings{RateBp: bp, CapScope: operation_setting.InviteCommissionCapPerRecharge}
			}
			order := func(t *testing.T, userId int, amount int64, applied *operation_setting.AppliedTopUpPromotion) string {
				t.Helper()
				names++
				topUp := TopUp{UserId: userId, Amount: amount, Money: float64(amount), TradeNo: fmt.Sprintf("commission-%d", names), PaymentMethod: "alipay", PaymentProvider: PaymentProviderEpay, Status: common.TopUpStatusPending}
				topUp.SetPromotion(applied)
				require.NoError(t, DB.Create(&topUp).Error)
				return topUp.TradeNo
			}
			pay := func(t *testing.T, tradeNo string) {
				t.Helper()
				_, err := RechargeEpay(tradeNo, "alipay", "127.0.0.1", nil)
				require.NoError(t, err)
			}
			topUpLogs := func(t *testing.T, userId int, key string) int64 {
				t.Helper()
				var count int64
				require.NoError(t, LOG_DB.Model(&Log{}).Where("user_id = ? AND type = ? AND other LIKE ?", userId, LogTypeTopup, "%"+key+"%").Count(&count).Error)
				return count
			}
			commissions := func(t *testing.T) []InviteCommission {
				t.Helper()
				var rows []InviteCommission
				require.NoError(t, DB.Order("id").Find(&rows).Error)
				return rows
			}

			t.Run("a top-up pays once however often its callback comes", func(t *testing.T) {
				inviter, invitee := setup(t, rate(500))
				tradeNo := order(t, invitee.Id, 10, nil)
				pay(t, tradeNo)
				pay(t, tradeNo)

				state := getUserAffState(t, inviter.Id)
				assert.Equal(t, 10*unit/20, state.AffQuota)
				assert.Equal(t, 10*unit/20, state.AffHistoryQuota)
				assert.Zero(t, state.Quota, "the commission goes to the invitation balance")
				assert.Equal(t, 10*unit, getUserQuotaFromDB(t, invitee.Id))
				assert.EqualValues(t, 1, topUpLogs(t, inviter.Id, "Commission from a top-up of an invited user: {{quota}}"))
				var grants int64
				require.NoError(t, DB.Model(&BonusGrant{}).Count(&grants).Error)
				assert.Zero(t, grants, "a commission never expires")
			})

			for _, tc := range []struct {
				name   string
				topUp  TopUp
				settle func(tradeNo string) error
				want   int64
			}{
				{"stripe", TopUp{Amount: 10, Money: 8, PaymentMethod: PaymentMethodStripe, PaymentProvider: PaymentProviderStripe}, func(tradeNo string) error { return Recharge(tradeNo, "customer", "127.0.0.1", nil) }, 8 * unit},
				{"creem", TopUp{Amount: 3 * unit, Money: 30, PaymentMethod: PaymentMethodCreem, PaymentProvider: PaymentProviderCreem}, func(tradeNo string) error { return RechargeCreem(tradeNo, "", "", "127.0.0.1") }, 3 * unit},
				{"waffo", TopUp{Amount: 10, Money: 10, PaymentMethod: PaymentMethodWaffo, PaymentProvider: PaymentProviderWaffo}, func(tradeNo string) error { return RechargeWaffo(tradeNo, "127.0.0.1", nil) }, 10 * unit},
				{"waffo pancake", TopUp{Amount: 10, Money: 10, PaymentMethod: PaymentMethodWaffoPancake, PaymentProvider: PaymentProviderWaffoPancake}, func(tradeNo string) error { return RechargeWaffoPancake(tradeNo, nil) }, 10 * unit},
				{"admin completion", TopUp{Amount: 10, Money: 70, PaymentMethod: "alipay", PaymentProvider: PaymentProviderEpay}, func(tradeNo string) error { return ManualCompleteTopUp(tradeNo, "127.0.0.1") }, 10 * unit},
			} {
				t.Run("a top-up settled by "+tc.name+" pays", func(t *testing.T) {
					inviter, invitee := setup(t, rate(500))
					tc.topUp.UserId, tc.topUp.TradeNo, tc.topUp.Status = invitee.Id, "commission-path", common.TopUpStatusPending
					require.NoError(t, DB.Create(&tc.topUp).Error)
					require.NoError(t, tc.settle("commission-path"))
					rows := commissions(t)
					require.Len(t, rows, 1)
					assert.Equal(t, tc.want, rows[0].BaseQuota)
					assert.EqualValues(t, tc.want/20, getUserAffState(t, inviter.Id).AffQuota)
				})
			}

			t.Run("a redemption code pays", func(t *testing.T) {
				inviter, invitee := setup(t, rate(725))
				require.NoError(t, DB.Create(&Redemption{Name: "code", Key: "20000000000000000000000000000001", Status: common.RedemptionCodeStatusEnabled, Quota: 100_001}).Error)
				_, err := Redeem("20000000000000000000000000000001", invitee.Id)
				require.NoError(t, err)
				_, err = Redeem("20000000000000000000000000000001", invitee.Id)
				require.Error(t, err)

				assert.Equal(t, 7_250, getUserAffState(t, inviter.Id).AffQuota, "rounded down")
				assert.EqualValues(t, 1, topUpLogs(t, inviter.Id, "Commission from a redemption code of an invited user: {{quota}}"))
			})

			t.Run("a recharge stands when its commission cannot be recorded", func(t *testing.T) {
				inviter, invitee := setup(t, rate(500))
				require.NoError(t, DB.Migrator().DropTable(&InviteCommission{}))
				pay(t, order(t, invitee.Id, 10, nil))
				assert.Equal(t, 10*unit, getUserQuotaFromDB(t, invitee.Id))
				assert.Zero(t, getUserAffState(t, inviter.Id).AffQuota)
				require.NoError(t, DB.AutoMigrate(&InviteCommission{}))
				pay(t, order(t, invitee.Id, 10, nil))
				assert.Equal(t, 10*unit/20, getUserAffState(t, inviter.Id).AffQuota)
			})

			t.Run("a paid subscription pays, one bought with the balance or given by an admin does not", func(t *testing.T) {
				inviter, invitee := setup(t, rate(500))
				previousPrice, quotaSetting := operation_setting.Price, operation_setting.GetQuotaSetting()
				previousQuotaSetting := *quotaSetting
				t.Cleanup(func() { operation_setting.Price, *quotaSetting = previousPrice, previousQuotaSetting })
				operation_setting.Price, quotaSetting.EnableSubscriptionBalancePay = 8, true
				plan := SubscriptionPlan{Title: "Plan", PriceAmount: 20, Currency: "USD", DurationUnit: SubscriptionDurationMonth, DurationValue: 1, Enabled: true, TotalAmount: 1000}
				require.NoError(t, DB.Create(&plan).Error)
				InvalidateSubscriptionPlanCache(plan.Id)
				for _, provider := range []string{PaymentProviderStripe, PaymentProviderEpay} {
					tradeNo := "commission-" + provider
					require.NoError(t, (&SubscriptionOrder{UserId: invitee.Id, PlanId: plan.Id, Money: 20, TradeNo: tradeNo, PaymentMethod: provider, PaymentProvider: provider, Status: common.TopUpStatusPending}).Insert())
					require.NoError(t, CompleteSubscriptionOrder(tradeNo, "", provider, ""))
					require.NoError(t, CompleteSubscriptionOrder(tradeNo, "", provider, ""))
				}
				// Stripe charged 20 USD; the 20 Epay charged buy 2.5 units at 8 each.
				paid := unit + 25*unit/200
				assert.Equal(t, paid, getUserAffState(t, inviter.Id).AffQuota)
				assert.EqualValues(t, 2, topUpLogs(t, inviter.Id, "Commission from a subscription of an invited user: {{quota}}"))

				require.NoError(t, DB.Model(&User{}).Where("id = ?", invitee.Id).Update("quota", 20*unit).Error)
				require.NoError(t, PurchaseSubscriptionWithBalance(invitee.Id, plan.Id))
				_, err := AdminBindSubscription(invitee.Id, plan.Id, "")
				require.NoError(t, err)
				assert.Equal(t, paid, getUserAffState(t, inviter.Id).AffQuota)
			})

			t.Run("the bonus of a promotion is not commissioned", func(t *testing.T) {
				inviter, invitee := setup(t, rate(1000))
				pay(t, order(t, invitee.Id, 10, bonusOffer("bbbbbbbbbbbbbbbb", 2*unit, false, false)))
				assert.Equal(t, 12*unit, getUserQuotaFromDB(t, invitee.Id))
				assert.Equal(t, unit, getUserAffState(t, inviter.Id).AffQuota)
			})

			t.Run("nothing is recorded without an inviter or with the commission off", func(t *testing.T) {
				inviter, invitee := setup(t, rate(500))
				pay(t, order(t, inviter.Id, 10, nil))
				operation_setting.SetInviteCommissionSettings(rate(0))
				pay(t, order(t, invitee.Id, 10, nil))
				assert.Empty(t, commissions(t))
				assert.Zero(t, getUserAffState(t, inviter.Id).AffHistoryQuota)
			})

			t.Run("only users who signed up since the start time pay", func(t *testing.T) {
				const since = 1_798_195_280
				settings := rate(500)
				settings.Since = since
				_, invitee := setup(t, settings)
				// nil: an account from before users.created_at existed.
				for _, signedUp := range []any{nil, since - 1, since} {
					require.NoError(t, DB.Model(&User{}).Where("id = ?", invitee.Id).Update("created_at", signedUp).Error)
					pay(t, order(t, invitee.Id, 10, nil))
					want := 0
					if signedUp == since {
						want = 1
					}
					assert.Len(t, commissions(t), want, "signed up at %v", signedUp)
				}
				settings.Since = 0
				operation_setting.SetInviteCommissionSettings(settings)
				require.NoError(t, DB.Model(&User{}).Where("id = ?", invitee.Id).Update("created_at", nil).Error)
				pay(t, order(t, invitee.Id, 10, nil))
				assert.Len(t, commissions(t), 2, "0 counts all invited users")
			})

			t.Run("a code that refunds empty responses pays nothing", func(t *testing.T) {
				_, invitee := setup(t, rate(500))
				require.NoError(t, DB.Create(&Redemption{Name: "空回退款-someone-12251830", Key: "20000000000000000000000000000002", Status: common.RedemptionCodeStatusEnabled, Quota: 100_000}).Error)
				_, err := Redeem("20000000000000000000000000000002", invitee.Id)
				require.NoError(t, err)
				assert.Empty(t, commissions(t))
			})

			t.Run("commissions the present rules would not pay are taken back once", func(t *testing.T) {
				const since = 1_798_195_280
				inviter, early := setup(t, rate(500))
				late, refunded := createReserveTestUser(t, 0), createReserveTestUser(t, 0)
				for _, invitee := range []User{late, refunded} {
					require.NoError(t, DB.Model(&User{}).Where("id = ?", invitee.Id).Updates(map[string]any{"inviter_id": inviter.Id, "created_at": since}).Error)
				}
				require.NoError(t, DB.Model(&User{}).Where("id = ?", early.Id).Update("created_at", nil).Error)
				pay(t, order(t, early.Id, 10, nil)) // 250,000 back
				pay(t, order(t, early.Id, 30, nil)) // 750,000 back
				pay(t, order(t, late.Id, 10, nil))  // 250,000 stays
				require.NoError(t, DB.Create(&Redemption{Name: "code", Key: "20000000000000000000000000000003", Status: common.RedemptionCodeStatusEnabled, Quota: 2_000_000}).Error)
				_, err := Redeem("20000000000000000000000000000003", refunded.Id) // 100,000 back
				require.NoError(t, err)
				require.NoError(t, DB.Model(&Redemption{}).Where("name = ?", "code").Update("name", "空回退款-someone-12251830").Error)
				// The inviter has a bonus that expires, moved 1,100,000 to the
				// wallet, the bonus first, and spent 500,000 of it.
				grantTestBonus(t, inviter.Id, BonusSourceInviter, 100_000, 30, common.GetTimestamp())
				require.Equal(t, 1_450_000, getUserAffState(t, inviter.Id).AffQuota)
				require.NoError(t, (&User{Id: inviter.Id}).TransferAffQuotaToQuota(1_100_000))
				require.NoError(t, DecreaseUserQuota(inviter.Id, 500_000, true))
				settings := rate(500)
				settings.Since = since
				operation_setting.SetInviteCommissionSettings(settings)
				want := []InviteCommissionRevocation{{InviterId: inviter.Id, Username: inviter.Username, Count: 3, Quota: 1_100_000, FromInvite: 350_000, FromWallet: 600_000, Uncollected: 150_000, Logs: 3}}

				preview, err := RevokeInviteCommissions(false)
				require.NoError(t, err)
				assert.Equal(t, want, preview)
				assert.Equal(t, 350_000, getUserAffState(t, inviter.Id).AffQuota, "a preview changes nothing")
				assert.EqualValues(t, 4, topUpLogs(t, inviter.Id, "Commission from"))

				done, err := RevokeInviteCommissions(true)
				require.NoError(t, err)
				assert.Equal(t, want, done)
				state := getUserAffState(t, inviter.Id)
				assert.Equal(t, []int{0, 0, 350_000}, []int{state.AffQuota, state.Quota, state.AffHistoryQuota})
				assert.EqualValues(t, 1, topUpLogs(t, inviter.Id, "Commission from"), "the log of the commission that stays")
				earned, err := inviteCommissionEarned(inviter.Id)
				require.NoError(t, err)
				assert.EqualValues(t, 250_000, earned)

				again, err := RevokeInviteCommissions(true)
				require.NoError(t, err)
				assert.Empty(t, again)

				// Usage a running server had not booked yet arrives: what was
				// taken too much goes back.
				require.NoError(t, DecreaseUserQuota(inviter.Id, 200_000, true))
				require.NoError(t, ReturnOverdrawnInviteCommissions(done))
				assert.Zero(t, getUserAffState(t, inviter.Id).Quota)
				assert.Equal(t, []int64{400_000, 350_000}, []int64{done[0].FromWallet, done[0].Uncollected})
				require.NoError(t, ReturnOverdrawnInviteCommissions(done))
				assert.Zero(t, getUserAffState(t, inviter.Id).Quota)
			})

			t.Run("a take-back that stopped after the logs goes on, also for deleted accounts", func(t *testing.T) {
				inviter, early := setup(t, rate(500))
				pay(t, order(t, early.Id, 10, nil))
				pay(t, order(t, early.Id, 10, nil))
				require.NoError(t, DB.Unscoped().Delete(&User{}, early.Id).Error)
				settings := rate(500)
				settings.Since = common.GetTimestamp() + 60
				operation_setting.SetInviteCommissionSettings(settings)
				var first Log
				require.NoError(t, LOG_DB.Where("user_id = ? AND type = ?", inviter.Id, LogTypeTopup).Order("id").First(&first).Error)
				require.NoError(t, LOG_DB.Where("id = ?", first.Id).Delete(&Log{}).Error)

				revocations, err := RevokeInviteCommissions(true)
				require.NoError(t, err)
				assert.Equal(t, []InviteCommissionRevocation{{InviterId: inviter.Id, Username: inviter.Username, Count: 2, Quota: 500_000, FromInvite: 500_000, Logs: 1, LogsMissing: 1}}, revocations)
				assert.Zero(t, topUpLogs(t, inviter.Id, "Commission from"))
			})

			for _, tc := range []struct {
				scope string
				want  []int64 // two top-ups of the first invitee, then one of the second
			}{
				{operation_setting.InviteCommissionCapPerRecharge, []int64{300_000, 300_000, 300_000}},
				{operation_setting.InviteCommissionCapPerInvitee, []int64{250_000, 50_000, 250_000}},
				{operation_setting.InviteCommissionCapPerInviter, []int64{250_000, 50_000, 0}},
			} {
				t.Run("cap per "+tc.scope, func(t *testing.T) {
					inviter, first := setup(t, operation_setting.InviteCommissionSettings{RateBp: 500, CapQuota: 300_000, CapScope: tc.scope})
					second := createReserveTestUser(t, 0)
					require.NoError(t, DB.Model(&User{}).Where("id = ?", second.Id).Update("inviter_id", inviter.Id).Error)
					amount := int64(10)
					if tc.scope == operation_setting.InviteCommissionCapPerRecharge {
						amount = 20
					}
					for _, userId := range []int{first.Id, first.Id, second.Id} {
						pay(t, order(t, userId, amount, nil))
					}
					var got []int64
					var total int64
					for _, row := range commissions(t) {
						got = append(got, row.Quota)
						total += row.Quota
						assert.Equal(t, InviteCommissionStatusGranted, row.Status)
					}
					assert.Equal(t, tc.want, got)
					assert.EqualValues(t, total, getUserAffState(t, inviter.Id).AffQuota)
					earned, err := inviteCommissionEarned(inviter.Id)
					require.NoError(t, err)
					assert.Equal(t, total, earned)
				})
			}

			t.Run("a commission left pending is granted later at the rate of its recharge", func(t *testing.T) {
				inviter, invitee := setup(t, rate(500))
				payment := operation_setting.GetPaymentSetting()
				payment.ComplianceConfirmed = false
				pay(t, order(t, invitee.Id, 10, nil))
				granted, err := GrantPendingInviteCommissions()
				require.NoError(t, err)
				assert.Zero(t, granted)
				assert.Zero(t, getUserAffState(t, inviter.Id).AffQuota)
				payment.ComplianceConfirmed = true
				operation_setting.SetInviteCommissionSettings(rate(0))

				granted, err = GrantPendingInviteCommissions()
				require.NoError(t, err)
				assert.Equal(t, 1, granted)
				assert.Equal(t, 10*unit/20, getUserAffState(t, inviter.Id).AffQuota)
			})

			t.Run("a deleted inviter gets nothing and is not retried", func(t *testing.T) {
				inviter, invitee := setup(t, rate(500))
				require.NoError(t, DB.Delete(&User{}, inviter.Id).Error)
				pay(t, order(t, invitee.Id, 10, nil))
				rows := commissions(t)
				require.Len(t, rows, 1)
				assert.Equal(t, InviteCommissionStatusVoid, rows[0].Status)
				assert.Zero(t, rows[0].Quota)
				assert.Equal(t, 10*unit, getUserQuotaFromDB(t, invitee.Id))
			})

			t.Run("concurrent grants pay once and never pass the cap", func(t *testing.T) {
				inviter, _ := setup(t, operation_setting.InviteCommissionSettings{RateBp: 500, CapQuota: 600_000, CapScope: operation_setting.InviteCommissionCapPerInviter})
				var trades []string
				for range 6 {
					invitee := createReserveTestUser(t, 0)
					require.NoError(t, DB.Model(&User{}).Where("id = ?", invitee.Id).Update("inviter_id", inviter.Id).Error)
					trades = append(trades, order(t, invitee.Id, 10, nil))
				}
				var wg sync.WaitGroup
				for _, tradeNo := range trades {
					wg.Go(func() {
						_, err := RechargeEpay(tradeNo, "alipay", "127.0.0.1", nil)
						assert.NoError(t, err)
					})
					wg.Go(func() {
						_, err := GrantPendingInviteCommissions()
						assert.NoError(t, err)
					})
				}
				wg.Wait()
				rows := commissions(t)
				require.Len(t, rows, 6)
				for _, row := range rows {
					assert.Equal(t, InviteCommissionStatusGranted, row.Status)
				}
				assert.Equal(t, 600_000, getUserAffState(t, inviter.Id).AffQuota)
			})
		})
	}
}

// With no sign-up reward the inviter still sees how many users joined, since
// their recharges pay a commission.
func TestInviteCommissionCountsRegistrations(t *testing.T) {
	setupBonusTest(t)
	common.QuotaForInviter, common.QuotaForInvitee = 0, 0
	inviter := createReserveTestUser(t, 0)
	register := func() {
		invitee := &User{Username: "invitee" + common.GetRandomString(6), Password: "invitee-password", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, InviterId: inviter.Id}
		require.NoError(t, invitee.Insert(inviter.Id))
	}
	register()
	assert.Zero(t, getUserAffState(t, inviter.Id).AffCount)
	operation_setting.SetInviteCommissionSettings(operation_setting.InviteCommissionSettings{RateBp: 500, CapScope: operation_setting.InviteCommissionCapPerRecharge})
	register()
	assert.Equal(t, 1, getUserAffState(t, inviter.Id).AffCount)
	assert.Zero(t, getUserAffState(t, inviter.Id).AffQuota)
}
