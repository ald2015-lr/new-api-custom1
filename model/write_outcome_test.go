package model

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/internal/dbfault"
	"github.com/glebarez/sqlite"
	mysqldriver "github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// onWriteOutcomeDialects runs test on SQLite and, when TEST_MYSQL_DSN and
// TEST_POSTGRES_DSN are set, on MySQL and PostgreSQL. DB is the dialect's
// database meanwhile, its COMMITs fail as the pool says.
func onWriteOutcomeDialects(t *testing.T, test func(t *testing.T, pool *dbfault.Pool)) {
	models := []any{&User{}, &Log{}, &Token{}, &TopUp{}, &Redemption{}, &Task{}, &Midjourney{}, &SubscriptionPlan{}, &SubscriptionOrder{}, &UserSubscription{}, &SubscriptionPreConsumeRecord{}, &BonusGrant{}, &InviteReward{}, &InviteCommission{}}
	for _, dialect := range []common.DatabaseType{common.DatabaseTypeSQLite, common.DatabaseTypeMySQL, common.DatabaseTypePostgreSQL} {
		t.Run(string(dialect), func(t *testing.T) {
			var dialector gorm.Dialector = sqliteDialector{sqlite.Dialector{DSN: ":memory:"}}
			switch dialect {
			case common.DatabaseTypeMySQL:
				dsn := os.Getenv("TEST_MYSQL_DSN")
				if dsn == "" {
					t.Skip("TEST_MYSQL_DSN is not configured")
				}
				dialector = newMySQLMigrationDialector(&mysql.Config{DSN: dsn})
			case common.DatabaseTypePostgreSQL:
				dsn := os.Getenv("TEST_POSTGRES_DSN")
				if dsn == "" {
					t.Skip("TEST_POSTGRES_DSN is not configured")
				}
				dialector = postgresMigrationDialector{postgres.Dialector{Config: &postgres.Config{DSN: dsn, PreferSimpleProtocol: true}}}
			}
			// As in production, where every database error carries a message.
			db, err := openDatabase(dialector, false)
			require.NoError(t, err)
			sqlDB, err := db.DB()
			require.NoError(t, err)
			sqlDB.SetMaxOpenConns(1)
			require.NoError(t, db.Migrator().DropTable(models...))
			require.NoError(t, db.AutoMigrate(models...))

			pool := dbfault.Use(t, db)
			previousDB, previousLogDB, previousPause := DB, LOG_DB, writeRepeatPause
			previousMain, previousLog := common.MainDatabaseType(), common.LogDatabaseType()
			DB, LOG_DB, writeRepeatPause = db, db, 0
			common.SetDatabaseTypes(dialect, dialect)
			initCol()
			t.Cleanup(func() {
				assert.NoError(t, db.Migrator().DropTable(models...))
				DB, LOG_DB, writeRepeatPause = previousDB, previousLogDB, previousPause
				common.SetDatabaseTypes(previousMain, previousLog)
				initCol()
				assert.NoError(t, sqlDB.Close())
			})
			test(t, pool)
		})
	}
}

func createMoneyUser(t *testing.T, quota int) *User {
	t.Helper()
	user := &User{Username: "money" + common.GetRandomString(8), Status: common.UserStatusEnabled, Quota: quota, AffCode: NewAffCode()}
	require.NoError(t, DB.Create(user).Error)
	return user
}

func storedUserQuota(t *testing.T, userId int) int {
	t.Helper()
	quota, err := GetUserQuota(userId, true)
	require.NoError(t, err)
	return quota
}

// The connection is lost at the COMMIT of a money transaction, once after the
// server got it and once before. The amount counts exactly once either way,
// also when the caller does it again.
func TestLostCommitAnswerMovesMoneyOnce(t *testing.T) {
	previousQuotaPerUnit := common.QuotaPerUnit
	common.QuotaPerUnit = 1000
	t.Cleanup(func() { common.QuotaPerUnit = previousQuotaPerUnit })

	onWriteOutcomeDialects(t, func(t *testing.T, pool *dbfault.Pool) {
		for _, applied := range []bool{true, false} {
			for _, tc := range []struct {
				name   string
				order  TopUp
				settle func(tradeNo string) error
				credit int
			}{
				{"epay", TopUp{Amount: 2, PaymentProvider: PaymentProviderEpay}, settleByEpay, 2000},
				{"stripe", TopUp{Money: 3, PaymentProvider: PaymentProviderStripe}, settleByStripe, 3000},
				{"creem", TopUp{Amount: 700, PaymentProvider: PaymentProviderCreem}, func(tradeNo string) error { return RechargeCreem(tradeNo, "", "", "127.0.0.1") }, 700},
				{"waffo", TopUp{Amount: 4, PaymentProvider: PaymentProviderWaffo}, settleByWaffo, 4000},
				{"waffo pancake", TopUp{Amount: 5, PaymentProvider: PaymentProviderWaffoPancake}, settleByWaffoPancake, 5000},
				{"administrator", TopUp{Amount: 6, PaymentProvider: PaymentProviderEpay}, settleByAdmin, 6000},
			} {
				t.Run(fmt.Sprintf("top-up by %s, applied %t", tc.name, applied), func(t *testing.T) {
					user := createMoneyUser(t, 100)
					order := tc.order
					order.UserId, order.TradeNo, order.Status = user.Id, "lost-"+common.GetRandomString(12), common.TopUpStatusPending
					require.NoError(t, DB.Create(&order).Error)

					pool.LoseCommit, pool.Applied = true, applied
					err := tc.settle(order.TradeNo)
					if applied {
						require.NoError(t, err, "the stored order shows that it went through")
					} else {
						require.True(t, IsWriteResultUnknown(err), "%v", err)
						assert.False(t, PaymentOrderRefused(err), "the gateway must call again")
						assert.Equal(t, 100, storedUserQuota(t, user.Id))
						require.NoError(t, tc.settle(order.TradeNo))
					}
					require.NoError(t, tc.settle(order.TradeNo), "a finished order is no error")
					assert.Equal(t, 100+tc.credit, storedUserQuota(t, user.Id))
					var logs int64
					require.NoError(t, DB.Model(&Log{}).Where("user_id = ? AND type = ?", user.Id, LogTypeTopup).Count(&logs).Error)
					assert.EqualValues(t, 1, logs)
				})
			}

			t.Run(fmt.Sprintf("subscription pre-charge refund, applied %t", applied), func(t *testing.T) {
				subscription := &UserSubscription{UserId: 1, AmountTotal: 9000, AmountUsed: 6000, Status: "active"}
				require.NoError(t, DB.Create(subscription).Error)
				requestId := "lost-" + common.GetRandomString(12)
				require.NoError(t, DB.Create(&SubscriptionPreConsumeRecord{RequestId: requestId, UserId: 1, UserSubscriptionId: subscription.Id, PreConsumed: 1000, Status: "consumed"}).Error)

				// The refund and the mark on the record are one transaction: with
				// two, losing the second one gave the amount back twice.
				pool.LoseCommit, pool.Applied, pool.Commits = true, applied, 0
				require.Error(t, RefundSubscriptionPreConsume(requestId))
				assert.Equal(t, 1, pool.Commits)
				require.NoError(t, RefundSubscriptionPreConsume(requestId))
				require.NoError(t, DB.Take(subscription, subscription.Id).Error)
				assert.EqualValues(t, 5000, subscription.AmountUsed)
			})

			for _, source := range []string{"wallet", "subscription"} {
				t.Run(fmt.Sprintf("refund of a failed task to the %s, applied %t", source, applied), func(t *testing.T) {
					user := createMoneyUser(t, 100)
					token := &Token{UserId: user.Id, Key: common.GetRandomString(48), RemainQuota: 300, UsedQuota: 1000}
					require.NoError(t, DB.Create(token).Error)
					subscription := &UserSubscription{UserId: user.Id, AmountTotal: 9000, AmountUsed: 6000, Status: "active"}
					require.NoError(t, DB.Create(subscription).Error)
					task := &Task{TaskID: GenerateTaskID(), UserId: user.Id, Quota: 1000, Status: TaskStatusFailure}
					task.PrivateData.BillingSource, task.PrivateData.SubscriptionId, task.PrivateData.TokenId = source, subscription.Id, token.Id
					// A bonus settlement after the charge takes the refund the long
					// way, with a transaction inside the transaction.
					task.PrivateData.WalletChargedAt = time.Now().Unix()
					require.NoError(t, DB.Model(user).Update("bonus_settled_at", time.Now().Unix()).Error)
					task.PrivateData.RefundDue = true
					require.NoError(t, DB.Create(task).Error)
					again := *task

					pool.LoseCommit, pool.Applied = true, applied
					paid, err := task.RefundAll()
					if applied {
						require.NoError(t, err)
						assert.True(t, paid)
						assert.Equal(t, -1000, task.Quota, "paid, not logged yet")
					} else {
						require.True(t, IsWriteResultUnknown(err), "%v", err)
						assert.Equal(t, 1000, task.Quota)
					}
					paid, err = again.RefundAll()
					require.NoError(t, err)
					assert.Equal(t, !applied, paid)

					paidTask := *task
					paidTask.Quota = -1000
					for _, want := range []bool{true, false} {
						finishing := paidTask
						first, err := finishing.FinishRefund()
						require.NoError(t, err)
						assert.Equal(t, want, first, "one call writes the log")
					}
					var stored Task
					require.NoError(t, DB.Take(&stored, task.ID).Error)
					assert.Zero(t, stored.Quota)

					require.NoError(t, DB.Take(token, token.Id).Error)
					assert.Equal(t, 1300, token.RemainQuota)
					assert.Zero(t, token.UsedQuota)
					require.NoError(t, DB.Take(subscription, subscription.Id).Error)
					if source == "wallet" {
						assert.Equal(t, 1100, storedUserQuota(t, user.Id))
						assert.EqualValues(t, 6000, subscription.AmountUsed)
					} else {
						assert.Equal(t, 100, storedUserQuota(t, user.Id))
						assert.EqualValues(t, 5000, subscription.AmountUsed)
					}
				})
			}

			t.Run(fmt.Sprintf("redemption codes, applied %t", applied), func(t *testing.T) {
				name := common.GetRandomString(12)
				codes := make([]*Redemption, 100)
				for i := range codes {
					codes[i] = &Redemption{Key: common.GetUUID(), Name: name, Quota: 5, Status: common.RedemptionCodeStatusEnabled}
				}
				pool.LoseCommit, pool.Applied, pool.Commits = true, applied, 0
				err := CreateRedemptions(codes)
				assert.Equal(t, 1, pool.Commits, "one statement for all codes")
				var stored int64
				require.NoError(t, DB.Model(&Redemption{}).Where("name = ?", name).Count(&stored).Error)
				if applied {
					require.NoError(t, err)
					assert.EqualValues(t, 100, stored)
				} else {
					require.Error(t, err)
					assert.False(t, IsWriteResultUnknown(err), "looking for a code settled it")
					assert.Zero(t, stored)
				}
			})

			t.Run(fmt.Sprintf("quota adjustment, applied %t", applied), func(t *testing.T) {
				user := createMoneyUser(t, 100)
				pool.LoseCommit, pool.Applied, pool.Commits = true, applied, 0
				_, err := AdjustUserQuota(user.Id, common.RoleRootUser, "add", 50)
				require.True(t, IsWriteResultUnknown(err), "%v", err)
				assert.Equal(t, 1, pool.Commits, "never repeated on its own")
			})
		}
	})
}

// A write runs again only after errors that show that it changed nothing.
func TestRepeatFailedWriteDatabaseErrors(t *testing.T) {
	previousPause := writeRepeatPause
	writeRepeatPause = 0
	t.Cleanup(func() { writeRepeatPause = previousPause })
	refused := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}

	for _, tc := range []struct {
		name          string
		err           error
		repeated      bool
		resultUnknown bool
	}{
		{"deadlock", &mysqldriver.MySQLError{Number: 1213}, true, false},
		{"lock wait timeout", &mysqldriver.MySQLError{Number: 1205}, true, false},
		{"too many connections", &mysqldriver.MySQLError{Number: 1040}, true, false},
		{"postgres deadlock", &pgconn.PgError{Code: "40P01"}, true, false},
		{"no connection", fmt.Errorf("wrapped: %w", refused), true, false},
		{"statement not sent", driver.ErrBadConn, true, false},
		{"lost before COMMIT", undoneTransactionError{mysqldriver.ErrInvalidConn}, true, false},
		{"lost after sending", mysqldriver.ErrInvalidConn, false, true},
		{"no answer in time", fmt.Errorf("wrapped: %w", context.DeadlineExceeded), false, true},
		{"server shutting down", &mysqldriver.MySQLError{Number: 1053}, false, true},
		{"connection of a proxy lost", &mysqldriver.MySQLError{Number: 2013}, false, true},
		{"garbled answer", mysqldriver.ErrMalformPkt, false, true},
		{"postgres ended by the administrator", &pgconn.PgError{Code: "57P01"}, false, true},
		{"postgres connection failure", &pgconn.PgError{Code: "08006"}, false, true},
		{"value taken", &mysqldriver.MySQLError{Number: 1062}, false, false},
		{"refused by the data", ErrWalletQuotaLimitExceeded, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempts := 0
			err := RepeatFailedWrite(func() error { attempts++; return tc.err })
			assert.Equal(t, tc.err, err)
			if tc.repeated {
				assert.Equal(t, 3, attempts)
			} else {
				assert.Equal(t, 1, attempts)
			}
			assert.Equal(t, tc.resultUnknown, IsWriteResultUnknown(err))
		})
	}

	// Whatever ends a connection to MySQL before the login is done, no statement
	// was sent, although the same error says the opposite later.
	for _, failure := range []error{
		&net.DNSError{Err: "no such host"}, mysqldriver.ErrInvalidConn, io.ErrUnexpectedEOF, &mysqldriver.MySQLError{Number: 1053},
	} {
		_, err := mysqlConnector{failingConnector{failure: failure}}.Connect(t.Context())
		require.ErrorIs(t, err, failure)
		assert.False(t, IsWriteResultUnknown(err), "%v", err)
		assert.True(t, writeMayBeRepeated(err), "%v", err)
	}
}

type failingConnector struct {
	driver.Connector
	failure error
}

func (c failingConnector) Connect(context.Context) (driver.Conn, error) { return nil, c.failure }

// The writes of a settlement, each of them one UPDATE between the START
// TRANSACTION and the COMMIT of gorm. A deadlock, and a connection lost before
// COMMIT, leave nothing behind: the write is tried again and counts once. A
// COMMIT without an answer is left alone.
func TestSettlementWritesRepeatOnlyCertainFailures(t *testing.T) {
	onWriteOutcomeDialects(t, func(t *testing.T, pool *dbfault.Pool) {
		var failure error
		failures := 0
		require.NoError(t, DB.Callback().Update().Before("gorm:update").Register("test:fail_updates", func(tx *gorm.DB) {
			if failures > 0 {
				failures--
				_ = tx.AddError(failure)
			}
		}))
		user := createMoneyUser(t, 1000)
		token := &Token{UserId: user.Id, Key: common.GetRandomString(48), RemainQuota: 1000, UsedQuota: 1000}
		require.NoError(t, DB.Create(token).Error)
		subscription := &UserSubscription{UserId: user.Id, AmountTotal: 9000, AmountUsed: 1000, Status: "active"}
		require.NoError(t, DB.Create(subscription).Error)
		wallet := func(t *testing.T) int { return storedUserQuota(t, user.Id) }
		remaining := func(t *testing.T) int {
			var stored Token
			require.NoError(t, DB.Take(&stored, token.Id).Error)
			return stored.RemainQuota
		}

		for _, tc := range []struct {
			name   string
			write  func() error
			stored func(t *testing.T) int
			change int
		}{
			{"wallet charge", func() error { return DecreaseUserQuota(user.Id, 100, false) }, wallet, -100},
			{"wallet refund", func() error { return RefundUserQuota(user.Id, 100, time.Now().Unix()) }, wallet, 100},
			{"wallet credit", func() error { return IncreaseUserQuota(user.Id, 100, false) }, wallet, 100},
			{"token charge", func() error { return DecreaseTokenQuota(token.Id, token.Key, 100) }, remaining, -100},
			{"token refund", func() error { return IncreaseTokenQuota(token.Id, token.Key, 100) }, remaining, 100},
			{"subscription charge", func() error {
				return RepeatFailedWrite(func() error { _, err := ConsumeUserSubscriptionUpTo(subscription.Id, 100); return err })
			}, func(t *testing.T) int {
				require.NoError(t, DB.Take(subscription, subscription.Id).Error)
				return int(subscription.AmountUsed)
			}, 100},
		} {
			t.Run(tc.name, func(t *testing.T) {
				before := tc.stored(t)
				failure, failures = &mysqldriver.MySQLError{Number: 1213}, 2
				require.NoError(t, tc.write())
				assert.Equal(t, before+tc.change, tc.stored(t), "deadlock")

				pool.LoseBegins, pool.Begins = 1, 0
				require.NoError(t, tc.write())
				assert.Equal(t, 2, pool.Begins)
				assert.Equal(t, before+2*tc.change, tc.stored(t), "lost at START TRANSACTION")

				failure, failures, pool.Begins = mysqldriver.ErrInvalidConn, 1, 0
				require.NoError(t, tc.write())
				assert.Equal(t, 2, pool.Begins)
				assert.Equal(t, before+3*tc.change, tc.stored(t), "lost at the UPDATE")

				pool.LoseBegins, pool.Begins = 3, 0
				err := tc.write()
				require.Error(t, err)
				assert.False(t, IsWriteResultUnknown(err), "%v", err)
				assert.Equal(t, 3, pool.Begins)
				assert.Equal(t, before+3*tc.change, tc.stored(t))

				for i, applied := range []bool{false, true} {
					pool.LoseCommit, pool.Applied, pool.Begins = true, applied, 0
					err = tc.write()
					assert.True(t, IsWriteResultUnknown(err), "%v", err)
					assert.Equal(t, 1, pool.Begins, "a lost COMMIT is not repeated")
					assert.Equal(t, before+(3+i)*tc.change, tc.stored(t))
				}
			})
		}
	})
}

// What changed nothing cannot be in doubt: a transaction that found nothing to
// change is not committed, so no answer can be lost, and a lost read, also one next
// to a write, is not an unknown result.
func TestNothingWrittenIsNotAnUnknownResult(t *testing.T) {
	onWriteOutcomeDialects(t, func(t *testing.T, pool *dbfault.Pool) {
		user := createMoneyUser(t, 100)
		token := &Token{UserId: user.Id, Key: common.GetRandomString(48), RemainQuota: 100}
		require.NoError(t, DB.Create(token).Error)
		plan := &SubscriptionPlan{Title: "Plan", Enabled: true, DurationUnit: SubscriptionDurationMonth, DurationValue: 1, TotalAmount: 1000}
		require.NoError(t, DB.Create(plan).Error)
		usedUp := &UserSubscription{UserId: user.Id, PlanId: plan.Id, AmountTotal: 1000, AmountUsed: 1000, Status: "active", EndTime: time.Now().Unix() + 86400}
		require.NoError(t, DB.Create(usedUp).Error)

		pool.LoseCommit, pool.Applied, pool.Commits = true, false, 0
		reserved, err := TryReserveUserQuota(user.Id, 101)
		require.NoError(t, err)
		assert.False(t, reserved)
		reserved, err = TryReserveTokenQuota(token.Id, token.Key, 101, false)
		require.NoError(t, err)
		assert.False(t, reserved)
		charged, err := ConsumeUserSubscriptionUpTo(usedUp.Id, 101)
		require.NoError(t, err)
		assert.Zero(t, charged)
		assert.Zero(t, pool.Commits)
		// A bonus settlement after the charge: the short way finds nothing to
		// change, the long way pays.
		now := time.Now().Unix()
		require.NoError(t, DB.Session(&gorm.Session{SkipDefaultTransaction: true}).Model(user).Update("bonus_settled_at", now).Error)
		pool.LoseCommit = false
		require.NoError(t, RefundUserQuota(user.Id, 50, now))
		assert.Equal(t, 1, pool.Commits)
		assert.Equal(t, 150, storedUserQuota(t, user.Id))
		// The last part of a subscription: the amount in question comes back
		// with the error.
		require.NoError(t, DB.Model(usedUp).Update("amount_used", 940).Error)
		pool.LoseCommit = true
		charged, err = ConsumeUserSubscriptionUpTo(usedUp.Id, 101)
		assert.True(t, IsWriteResultUnknown(err), "%v", err)
		assert.EqualValues(t, 60, charged)

		lostReads := 0
		require.NoError(t, DB.Callback().Query().Before("gorm:query").Register("test:lose_reads", func(tx *gorm.DB) {
			if lostReads > 0 {
				lostReads--
				_ = tx.AddError(mysqldriver.ErrInvalidConn)
			}
		}))
		for _, lost := range []int{1, 2, 3} {
			lostReads = lost
			allowed, err := UserActiveSubscriptionsAllowWalletOverflow(user.Id)
			assert.Equal(t, lost < 3, allowed)
			if lost < 3 {
				require.NoError(t, err)
				continue
			}
			require.Error(t, err)
			assert.False(t, IsWriteResultUnknown(err), "%v", err)
		}
		buy := func() error { return PurchaseSubscriptionWithBalance(user.Id, plan.Id) }
		assign := func() error { _, err := AdminBindSubscription(user.Id, plan.Id, ""); return err }
		for _, write := range []func() error{buy, assign} {
			InvalidateSubscriptionPlanCache(plan.Id)
			lostReads = 1
			err := write()
			require.Error(t, err)
			assert.False(t, IsWriteResultUnknown(err), "the plan: %v", err)
			pool.LoseBegins = 1
			err = write()
			require.Error(t, err)
			assert.False(t, IsWriteResultUnknown(err), "START TRANSACTION: %v", err)
			if common.UsingMainDatabase(common.DatabaseTypeSQLite) {
				continue // the clock of the database takes a second connection
			}
			pool.SetMaxOpenConns(2)
			pool.LoseCommit = true
			assert.True(t, IsWriteResultUnknown(write()), "COMMIT")
		}
	})
}

// A database that does not answer must not make a paid order look unknown.
func TestPaymentOrderReadFailureIsNotAMissingOrder(t *testing.T) {
	onWriteOutcomeDialects(t, func(t *testing.T, _ *dbfault.Pool) {
		user := createMoneyUser(t, 0)
		require.NoError(t, (&SubscriptionOrder{UserId: user.Id, PlanId: 1, TradeNo: "paid", PaymentProvider: PaymentProviderStripe, Status: common.TopUpStatusPending}).Insert())
		down := false
		require.NoError(t, DB.Callback().Query().Before("gorm:query").Register("test:down", func(tx *gorm.DB) {
			if down {
				_ = tx.AddError(mysqldriver.ErrInvalidConn)
			}
		}))
		complete := func(tradeNo string) error {
			return CompleteSubscriptionOrder(tradeNo, "", PaymentProviderStripe, "")
		}
		for _, settle := range []func(string) error{
			complete, settleByEpay, settleByStripe, settleByWaffo, settleByWaffoPancake,
			func(tradeNo string) error { return RechargeCreem(tradeNo, "", "", "") },
			func(tradeNo string) error {
				return UpdatePendingTopUpStatus(tradeNo, PaymentProviderStripe, common.TopUpStatusExpired)
			},
			func(tradeNo string) error { return ExpireSubscriptionOrder(tradeNo, PaymentProviderStripe) },
		} {
			down = true
			err := settle("paid")
			require.Error(t, err)
			assert.False(t, PaymentOrderRefused(err), "%v", err)
			down = false
			err = settle("not here")
			require.Error(t, err)
			assert.True(t, PaymentOrderRefused(err), "%v", err)
		}
		assert.True(t, PaymentOrderRefused(gorm.ErrRecordNotFound), "the user or plan of the order is gone")
	})
}

func TestTakenAccountValuesAreExplained(t *testing.T) {
	onWriteOutcomeDialects(t, func(t *testing.T, _ *dbfault.Pool) {
		user := createMoneyUser(t, 0)
		insert := func(username string, affCode string) error {
			return ExplainTakenAccountValue(DB.Create(&User{Username: username, AffCode: affCode, Password: "x"}).Error)
		}
		assert.Equal(t, ErrUsernameTaken, insert(user.Username, NewAffCode()))
		assert.Equal(t, ErrAccountValueTaken, insert("someone-else", user.AffCode))

		signUp := &User{Username: "signup" + common.GetRandomString(6), Password: "password-1", Role: common.RoleCommonUser}
		require.NoError(t, signUp.Insert(0))
		assert.Len(t, signUp.AffCode, 8)
		taken := &User{Username: signUp.Username, Password: "password-1", Role: common.RoleCommonUser}
		assert.ErrorIs(t, taken.Insert(0), ErrUsernameTaken)
	})
}

func TestGetTasksWithRefundDue(t *testing.T) {
	onWriteOutcomeDialects(t, func(t *testing.T, _ *dbfault.Pool) {
		now := time.Now().Unix()
		add := func(taskID string, updatedAt int64, change func(task *Task)) {
			task := &Task{TaskID: taskID, Quota: 500, Status: TaskStatusInProgress, CreatedAt: now - 3600, UpdatedAt: updatedAt}
			require.NoError(t, DB.Create(task).Error)
			task.Status = TaskStatusFailure
			change(task)
			won, err := task.UpdateWithStatus(TaskStatusInProgress)
			require.NoError(t, err)
			require.True(t, won)
			require.NoError(t, DB.Model(task).UpdateColumn("updated_at", updatedAt).Error)
		}
		unchanged := func(*Task) {}
		add("due", now-1200, unchanged)
		add("just failed, being settled", now-60, unchanged)
		add("too old", now-4*24*3600, unchanged)
		setQuota := func(quota int) func(*Task) {
			return func(task *Task) { require.NoError(t, DB.Model(task).UpdateColumn("quota", quota).Error) }
		}
		add("cost nothing", now-1200, setQuota(0))
		add("finished", now-1200, func(task *Task) { task.Status = TaskStatusSuccess })
		// A failed task of an older version may have been refunded already.
		require.NoError(t, DB.Create(&Task{TaskID: "older version", Quota: 500, Status: TaskStatusFailure, CreatedAt: now - 3600, UpdatedAt: now - 1200}).Error)
		charged := &Task{TaskID: "charged for its usage", Quota: 500, Status: TaskStatusFailure, CreatedAt: now - 3600, UpdatedAt: now - 1200}
		charged.PrivateData.RefundDue = true
		require.NoError(t, DB.Create(charged).Error)
		require.NoError(t, charged.ClearRefundDue())
		require.NoError(t, DB.Model(charged).UpdateColumn("updated_at", now-1200).Error)

		add("due to another user", now-1200, func(task *Task) { task.UserId = 7 })
		// Paid, but the process ended before it was logged.
		add("paid", now-1200, setQuota(-500))
		// The vendor delivered the task and reports a failure later on.
		delivered := &Task{TaskID: "delivered", Quota: 500, Status: TaskStatusSuccess, CreatedAt: now - 3600}
		require.NoError(t, DB.Create(delivered).Error)
		delivered.Status = TaskStatusFailure
		_, err := delivered.UpdateWithStatus(TaskStatusSuccess)
		require.NoError(t, err)
		require.NoError(t, DB.Model(delivered).UpdateColumn("updated_at", now-1200).Error)

		for _, tc := range []struct {
			except []int
			want   []string
		}{{nil, []string{"due", "due to another user", "paid"}}, {[]int{7, 8}, []string{"due", "paid"}}} {
			due, err := GetTasksWithRefundDue(10, tc.except)
			require.NoError(t, err)
			var ids []string
			for _, task := range due {
				ids = append(ids, task.TaskID)
			}
			assert.Equal(t, tc.want, ids)
		}
	})
}

// A drawing fails together with its refund. Whatever the refund meets, a later
// pass that reads the task again finds it either refunded or unfinished.
func TestFailedDrawingIsRefundedOnce(t *testing.T) {
	onWriteOutcomeDialects(t, func(t *testing.T, pool *dbfault.Pool) {
		stored := func(t *testing.T, id int) Midjourney {
			var task Midjourney
			require.NoError(t, DB.Take(&task, id).Error)
			return task
		}
		fail := func(task Midjourney) (ended bool, err error) {
			fromStatus := task.Status
			task.Status, task.Progress = "FAILURE", "100%"
			ended, _, err = task.FailWithRefund(fromStatus)
			return ended, err
		}
		for _, tc := range []struct {
			name             string
			applied, away    bool
			loseBegin        bool
			unknown, retried bool
		}{
			{name: "COMMIT arrived", applied: true},
			{name: "COMMIT arrived, database away", applied: true, away: true, unknown: true},
			{name: "COMMIT lost", unknown: true, retried: true},
			{name: "COMMIT lost, database away", away: true, unknown: true, retried: true},
			{name: "START TRANSACTION lost", loseBegin: true, retried: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				user := createMoneyUser(t, 1000)
				token := &Token{UserId: user.Id, Key: common.GetRandomString(32), Status: common.TokenStatusEnabled, RemainQuota: 200, UsedQuota: 700}
				require.NoError(t, DB.Create(token).Error)
				task := &Midjourney{UserId: user.Id, MjId: "drawing", Status: "IN_PROGRESS", Progress: "10%", Quota: 700, TokenId: token.Id}
				require.NoError(t, task.Insert())
				read := stored(t, task.Id)

				if tc.loseBegin {
					pool.LoseBegins = 1
				} else {
					pool.LoseCommit, pool.Applied, pool.GoAway = true, tc.applied, tc.away
				}
				ended, err := fail(read)
				pool.GoAway = false
				pool.Down.Store(false)
				assert.Equal(t, tc.unknown, IsWriteResultUnknown(err), "%v", err)
				assert.Equal(t, err == nil, ended)
				assert.Equal(t, tc.unknown || tc.retried, err != nil)

				ended, err = fail(read) // the next pass, or another server
				require.NoError(t, err)
				assert.Equal(t, tc.retried, ended)
				ended, err = fail(read)
				require.NoError(t, err)
				assert.False(t, ended)

				assert.Equal(t, 1700, storedUserQuota(t, user.Id))
				require.NoError(t, DB.Take(token, token.Id).Error)
				assert.Equal(t, 900, token.RemainQuota)
				assert.Zero(t, token.UsedQuota)
				after := stored(t, task.Id)
				assert.Equal(t, []any{"FAILURE", "100%", 0}, []any{after.Status, after.Progress, after.Quota})
			})
		}

		t.Run("read before the charge was stored", func(t *testing.T) {
			user := createMoneyUser(t, 0)
			token := &Token{UserId: user.Id, Key: common.GetRandomString(32), Status: common.TokenStatusEnabled, UsedQuota: 700}
			require.NoError(t, DB.Create(token).Error)
			task := &Midjourney{UserId: user.Id, MjId: "early", Status: "", Progress: "0%", Quota: 700}
			require.NoError(t, task.Insert())
			read := stored(t, task.Id)
			task.TokenId, task.BillingChannelId = token.Id, 9
			pool.LoseCommit, pool.Applied = true, false
			require.NoError(t, task.UpdateBillingState(), "it may be stored twice")
			read.Status, read.Progress = "IN_PROGRESS", "50%"
			won, err := read.UpdateWithStatus("")
			require.NoError(t, err)
			require.True(t, won)
			assert.Equal(t, token.Id, stored(t, task.Id).TokenId, "a poller keeps what the charge stored")
			ended, err := fail(read)
			require.NoError(t, err)
			assert.True(t, ended)
			require.NoError(t, DB.Take(token, token.Id).Error)
			assert.Equal(t, 700, token.RemainQuota)
		})
	})
}

// The submitting server stores what it really charged while a poller works on
// the same task. Neither may undo what the other has stored.
func TestRecordChargeAndPollersKeepEachOthersState(t *testing.T) {
	onWriteOutcomeDialects(t, func(t *testing.T, _ *dbfault.Pool) {
		stored := func(t *testing.T, task *Task) *Task {
			var row Task
			require.NoError(t, DB.Take(&row, task.ID).Error)
			return &row
		}
		submitted := func(t *testing.T) (submitter, poller *Task) {
			submitter = &Task{TaskID: GenerateTaskID(), UserId: 1, Quota: 1000, Status: TaskStatusInProgress}
			require.NoError(t, submitter.Insert())
			return submitter, stored(t, submitter)
		}

		t.Run("finished meanwhile", func(t *testing.T) {
			submitter, poller := submitted(t)
			poller.Status, poller.PrivateData.ResultURL = TaskStatusSuccess, "https://cdn.example.com/v.mp4"
			_, err := poller.UpdateWithStatus(TaskStatusInProgress)
			require.NoError(t, err)
			require.NoError(t, submitter.RecordCharge(1500))
			row := stored(t, submitter)
			assert.Equal(t, 1500, row.Quota)
			assert.EqualValues(t, TaskStatusSuccess, row.Status)
			assert.Equal(t, "https://cdn.example.com/v.mp4", row.PrivateData.ResultURL)
		})
		t.Run("failed meanwhile, refund not made", func(t *testing.T) {
			submitter, poller := submitted(t)
			poller.Status = TaskStatusFailure
			_, err := poller.UpdateWithStatus(TaskStatusInProgress)
			require.NoError(t, err)
			require.NoError(t, submitter.RecordCharge(1500))
			row := stored(t, submitter)
			assert.Equal(t, 1500, row.Quota)
			assert.True(t, row.PrivateData.RefundDue)
		})
		t.Run("refunded meanwhile", func(t *testing.T) {
			submitter, _ := submitted(t)
			require.NoError(t, DB.Model(&Task{}).Where("id = ?", submitter.ID).UpdateColumn("quota", 0).Error)
			require.Error(t, submitter.RecordCharge(1500), "the caller has to log it")
			assert.Zero(t, stored(t, submitter).Quota)
		})
		t.Run("polled meanwhile", func(t *testing.T) {
			submitter, poller := submitted(t)
			require.NoError(t, submitter.RecordCharge(1500))
			poller.Status = TaskStatusFailure
			_, err := poller.UpdateWithStatus(TaskStatusInProgress)
			require.NoError(t, err)
			row := stored(t, submitter)
			assert.Equal(t, 1500, row.Quota)
			assert.True(t, row.PrivateData.RefundDue)
		})
	})
}

// A submission that was not stored is refunded by its caller, so a row that is
// there after all must be noticed: it would be refunded again. As long as the
// database does not answer, the result stays unknown.
func TestTaskInsertFindsItsRowAfterALostAnswer(t *testing.T) {
	previousPause := TaskInsertLookAgainAfter
	TaskInsertLookAgainAfter = 0
	t.Cleanup(func() { TaskInsertLookAgainAfter = previousPause })
	// submission is a task and how it is stored.
	type submission struct {
		insert func() error
		await  func(err error) error
		id     func() int64
	}
	video := func() submission {
		task := &Task{TaskID: GenerateTaskID(), UserId: 1, Quota: 500}
		return submission{task.Insert, task.AwaitInsertResult, func() int64 { return task.ID }}
	}
	drawing := func() submission {
		task := &Midjourney{MjId: common.GetRandomString(12), UserId: 1, SubmitTime: time.Now().UnixMilli(), Quota: 500}
		return submission{task.Insert, task.AwaitInsertResult, func() int64 { return int64(task.Id) }}
	}
	onWriteOutcomeDialects(t, func(t *testing.T, pool *dbfault.Pool) {
		for kind, submit := range map[string]func() submission{"video": video, "drawing": drawing} {
			for _, away := range []bool{false, true} {
				for _, applied := range []bool{true, false} {
					t.Run(fmt.Sprintf("%s, applied %t, database away %t", kind, applied, away), func(t *testing.T) {
						task := submit()
						pool.LoseCommit, pool.Applied, pool.GoAway = true, applied, away
						err := task.insert()
						if away {
							require.True(t, IsWriteResultUnknown(err), "%v", err)
							pool.GoAway = false
							pool.Down.Store(false)
							err = task.await(err)
						}
						if applied {
							require.NoError(t, err)
							assert.NotZero(t, task.id())
						} else {
							require.Error(t, err)
							assert.False(t, IsWriteResultUnknown(err), "the row is not there")
						}
					})
				}
			}
			pool.LoseBegins = 1
			require.NoError(t, submit().insert(), "nothing was sent, so it may be sent again")
		}
	})
}
