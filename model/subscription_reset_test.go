package model

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/glebarez/sqlite"
	mysqldriver "github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

func seedSubscriptionResetPlan(t *testing.T, plan *SubscriptionPlan) {
	t.Helper()
	require.NoError(t, DB.Create(plan).Error)
}

func seedSubscriptionResetSub(t *testing.T, sub *UserSubscription) {
	t.Helper()
	require.NoError(t, DB.Create(sub).Error)
}

func getSubscriptionResetSub(t *testing.T, id int) UserSubscription {
	t.Helper()
	var sub UserSubscription
	require.NoError(t, DB.Where("id = ?", id).First(&sub).Error)
	return sub
}

func TestRefundSubscriptionPreConsumeDatabaseMatrix(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			var driver gorm.Dialector
			switch dialect {
			case "sqlite":
				// Use separate connections to a WAL file, with the production transaction mode.
				driver = sqlite.Open(filepath.Join(t.TempDir(), "refund.db") + "?_pragma=busy_timeout(1000)&_pragma=journal_mode(WAL)&_txlock=immediate")
			case "mysql":
				dsn := os.Getenv("TEST_MYSQL_DSN")
				if dsn == "" {
					t.Skip("TEST_MYSQL_DSN not configured")
				}
				driver = mysql.Open(dsn)
			case "postgres":
				dsn := os.Getenv("TEST_POSTGRES_DSN")
				if dsn == "" {
					t.Skip("TEST_POSTGRES_DSN not configured")
				}
				driver = postgres.Open(dsn)
			}
			db, err := gorm.Open(driver, &gorm.Config{NamingStrategy: schema.NamingStrategy{TablePrefix: "refund_test_"}})
			require.NoError(t, err)
			pool, err := db.DB()
			require.NoError(t, err)
			previousDB, previousType := DB, common.MainDatabaseType()
			DB = db
			common.SetMainDatabaseType(common.DatabaseType(dialect))
			t.Cleanup(func() {
				DB = previousDB
				common.SetMainDatabaseType(previousType)
				assert.NoError(t, db.Migrator().DropTable(&SubscriptionPreConsumeRecord{}, &UserSubscription{}))
				assert.NoError(t, pool.Close())
			})
			require.NoError(t, db.AutoMigrate(&UserSubscription{}, &SubscriptionPreConsumeRecord{}))
			sub := UserSubscription{UserId: 1, AmountTotal: 100, AmountUsed: 70, Status: "active"}
			seedSubscriptionResetSub(t, &sub)
			record := SubscriptionPreConsumeRecord{
				RequestId: "refund-once", UserId: sub.UserId, UserSubscriptionId: sub.Id,
				PreConsumed: 20, Status: "consumed",
			}
			require.NoError(t, db.Create(&record).Error)

			// A failed status write must also roll back the quota adjustment.
			writeErr := errors.New("refund status write failed")
			failStatus := true
			require.NoError(t, db.Callback().Update().Before("gorm:update").Register("fail_refund_status", func(tx *gorm.DB) {
				if _, ok := tx.Statement.Model.(*SubscriptionPreConsumeRecord); ok && failStatus {
					tx.AddError(writeErr)
				}
			}))
			require.ErrorIs(t, RefundSubscriptionPreConsume(record.RequestId), writeErr)
			assert.EqualValues(t, 70, getSubscriptionResetSub(t, sub.Id).AmountUsed)
			require.NoError(t, db.First(&record, record.Id).Error)
			assert.Equal(t, "consumed", record.Status)

			failStatus = false
			// SQLite's immediate transactions already serialize writers at BEGIN.
			var firstRead <-chan struct{}
			if dialect != "sqlite" {
				firstRead = holdFirstRefundAfterRead(t, db)
			}
			firstDone := make(chan error, 1)
			go func() { firstDone <- RefundSubscriptionPreConsume(record.RequestId) }()
			if firstRead != nil {
				select {
				case <-firstRead:
				case err := <-firstDone:
					require.NoError(t, err)
					t.Fatal("first refund finished without reading the pre-consumption record")
				}
			}
			secondErr := RefundSubscriptionPreConsume(record.RequestId)
			require.NoError(t, <-firstDone)
			if dialect == "sqlite" {
				require.NoError(t, secondErr)
			} else {
				// Retry the blocked refund after the lock holder commits.
				assert.Error(t, secondErr)
				require.NoError(t, RefundSubscriptionPreConsume(record.RequestId))
			}
			assert.EqualValues(t, 50, getSubscriptionResetSub(t, sub.Id).AmountUsed)
			require.NoError(t, db.First(&record, record.Id).Error)
			assert.Equal(t, "refunded", record.Status)
		})
	}
}

func holdFirstRefundAfterRead(t *testing.T, db *gorm.DB) <-chan struct{} {
	t.Helper()
	firstRead := make(chan struct{})
	secondRead := make(chan struct{})
	var reads atomic.Int32

	// Bound the competing SELECT on its own connection. Only a database lock
	// timeout proves contention; slow scheduling must never count as success.
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("limit_refund_lock_wait", func(tx *gorm.DB) {
		if _, ok := tx.Statement.Dest.(*SubscriptionPreConsumeRecord); !ok || reads.Load() != 1 {
			return
		}
		timeoutSQL := "SET LOCAL lock_timeout = '250ms'"
		if common.UsingMainDatabase(common.DatabaseTypeMySQL) {
			timeoutSQL = "SET SESSION innodb_lock_wait_timeout = 1"
		}
		_, err := tx.Statement.ConnPool.ExecContext(tx.Statement.Context, timeoutSQL)
		tx.AddError(err)
	}))
	require.NoError(t, db.Callback().Query().After("gorm:query").Register("hold_first_refund", func(tx *gorm.DB) {
		if _, ok := tx.Statement.Dest.(*SubscriptionPreConsumeRecord); !ok {
			return
		}
		switch reads.Add(1) {
		case 1:
			if tx.Error != nil {
				return
			}
			close(firstRead)
			select {
			case <-secondRead:
			case <-time.After(5 * time.Second):
				tx.AddError(errors.New("second refund did not finish its record query"))
			}
		case 2:
			if common.UsingMainDatabase(common.DatabaseTypeMySQL) {
				var lockErr *mysqldriver.MySQLError
				if assert.ErrorAs(t, tx.Error, &lockErr) {
					assert.EqualValues(t, 1205, lockErr.Number)
				}
			} else {
				var lockErr *pgconn.PgError
				if assert.ErrorAs(t, tx.Error, &lockErr) {
					assert.Equal(t, "55P03", lockErr.Code)
				}
			}
			close(secondRead)
		}
	}))
	return firstRead
}

func TestAdminResetUserSubscriptionsByPlanResetsAllActiveMatchesAndAdvancesTime(t *testing.T) {
	truncateTables(t)

	now := GetDBTimestamp()
	plan := &SubscriptionPlan{
		Id:               9101,
		Title:            "Pro",
		PriceAmount:      10,
		DurationUnit:     SubscriptionDurationMonth,
		DurationValue:    1,
		TotalAmount:      1000,
		QuotaResetPeriod: SubscriptionResetDaily,
	}
	otherPlan := &SubscriptionPlan{
		Id:               9102,
		Title:            "Basic",
		PriceAmount:      1,
		DurationUnit:     SubscriptionDurationMonth,
		DurationValue:    1,
		TotalAmount:      100,
		QuotaResetPeriod: SubscriptionResetDaily,
	}
	seedSubscriptionResetPlan(t, plan)
	seedSubscriptionResetPlan(t, otherPlan)

	activeEnd := now + 30*24*3600
	expiredEnd := now - 1
	seedSubscriptionResetSub(t, &UserSubscription{Id: 9201, UserId: 101, PlanId: plan.Id, AmountTotal: 1000, AmountUsed: 300, StartTime: now - 3600, EndTime: activeEnd, Status: "active", LastResetTime: now - 3600, NextResetTime: now + 120})
	seedSubscriptionResetSub(t, &UserSubscription{Id: 9202, UserId: 101, PlanId: plan.Id, AmountTotal: 1000, AmountUsed: 500, StartTime: now - 3600, EndTime: activeEnd, Status: "active", LastResetTime: now - 3600, NextResetTime: now + 120})
	seedSubscriptionResetSub(t, &UserSubscription{Id: 9203, UserId: 101, PlanId: otherPlan.Id, AmountTotal: 100, AmountUsed: 60, StartTime: now - 3600, EndTime: activeEnd, Status: "active", LastResetTime: now - 3600, NextResetTime: now + 120})
	seedSubscriptionResetSub(t, &UserSubscription{Id: 9204, UserId: 101, PlanId: plan.Id, AmountTotal: 1000, AmountUsed: 700, StartTime: now - 7200, EndTime: expiredEnd, Status: "active", LastResetTime: now - 3600, NextResetTime: now - 10})
	seedSubscriptionResetSub(t, &UserSubscription{Id: 9205, UserId: 102, PlanId: plan.Id, AmountTotal: 1000, AmountUsed: 800, StartTime: now - 3600, EndTime: activeEnd, Status: "active", LastResetTime: now - 3600, NextResetTime: now + 120})
	seedSubscriptionResetSub(t, &UserSubscription{Id: 9206, UserId: 101, PlanId: plan.Id, AmountTotal: 1000, AmountUsed: 900, StartTime: now - 3600, EndTime: activeEnd, Status: "cancelled", LastResetTime: now - 3600, NextResetTime: now + 120})

	beforeReset := GetDBTimestamp()
	result, err := AdminResetUserSubscriptionsByPlan(101, plan.Id, true)
	afterReset := GetDBTimestamp()

	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, plan.Id, result.PlanId)
	assert.Equal(t, 2, result.MatchedCount)
	assert.Equal(t, 2, result.ResetCount)
	assert.Equal(t, 1, result.UserCount)
	assert.Equal(t, []int{101}, result.AffectedUserIds)
	assert.True(t, result.AdvanceResetTime)

	for _, id := range []int{9201, 9202} {
		sub := getSubscriptionResetSub(t, id)
		assert.Zero(t, sub.AmountUsed)
		assert.GreaterOrEqual(t, sub.LastResetTime, beforeReset)
		assert.LessOrEqual(t, sub.LastResetTime, afterReset)
		assert.Equal(t, calcNextResetTime(time.Unix(sub.LastResetTime, 0), plan, sub.EndTime), sub.NextResetTime)
	}
	assert.EqualValues(t, 60, getSubscriptionResetSub(t, 9203).AmountUsed)
	assert.EqualValues(t, 700, getSubscriptionResetSub(t, 9204).AmountUsed)
	assert.EqualValues(t, 800, getSubscriptionResetSub(t, 9205).AmountUsed)
	assert.EqualValues(t, 900, getSubscriptionResetSub(t, 9206).AmountUsed)
}

func TestAdminResetUserSubscriptionsByPlanKeepsResetTimes(t *testing.T) {
	truncateTables(t)

	now := GetDBTimestamp()
	plan := &SubscriptionPlan{
		Id:               9301,
		Title:            "Team",
		PriceAmount:      20,
		DurationUnit:     SubscriptionDurationMonth,
		DurationValue:    1,
		TotalAmount:      2000,
		QuotaResetPeriod: SubscriptionResetMonthly,
	}
	seedSubscriptionResetPlan(t, plan)

	lastReset := now - 86400
	nextReset := now + 86400
	seedSubscriptionResetSub(t, &UserSubscription{Id: 9302, UserId: 201, PlanId: plan.Id, AmountTotal: 2000, AmountUsed: 1200, StartTime: now - 172800, EndTime: now + 30*24*3600, Status: "active", LastResetTime: lastReset, NextResetTime: nextReset})

	result, err := AdminResetUserSubscriptionsByPlan(201, plan.Id, false)

	require.NoError(t, err)
	assert.False(t, result.AdvanceResetTime)
	sub := getSubscriptionResetSub(t, 9302)
	assert.Zero(t, sub.AmountUsed)
	assert.Equal(t, lastReset, sub.LastResetTime)
	assert.Equal(t, nextReset, sub.NextResetTime)
}

func TestAdminResetUserSubscriptionsByPlanNoActiveMatchReturnsError(t *testing.T) {
	truncateTables(t)

	now := GetDBTimestamp()
	plan := &SubscriptionPlan{
		Id:            9401,
		Title:         "Expired",
		PriceAmount:   10,
		DurationUnit:  SubscriptionDurationMonth,
		DurationValue: 1,
		TotalAmount:   1000,
	}
	seedSubscriptionResetPlan(t, plan)
	seedSubscriptionResetSub(t, &UserSubscription{Id: 9402, UserId: 301, PlanId: plan.Id, AmountTotal: 1000, AmountUsed: 500, StartTime: now - 7200, EndTime: now - 1, Status: "active"})

	result, err := AdminResetUserSubscriptionsByPlan(301, plan.Id, true)

	require.Error(t, err)
	assert.Nil(t, result)
	assert.True(t, strings.Contains(err.Error(), "This user has no active subscription to this plan"))
}

func TestAdminResetPlanSubscriptionsResetsAllActiveUsers(t *testing.T) {
	truncateTables(t)

	now := GetDBTimestamp()
	plan := &SubscriptionPlan{
		Id:               9501,
		Title:            "Business",
		PriceAmount:      30,
		DurationUnit:     SubscriptionDurationMonth,
		DurationValue:    1,
		TotalAmount:      3000,
		QuotaResetPeriod: SubscriptionResetNever,
	}
	seedSubscriptionResetPlan(t, plan)

	activeEnd := now + 30*24*3600
	seedSubscriptionResetSub(t, &UserSubscription{Id: 9502, UserId: 401, PlanId: plan.Id, AmountTotal: 3000, AmountUsed: 1000, StartTime: now - 3600, EndTime: activeEnd, Status: "active", LastResetTime: now - 3600, NextResetTime: now + 10})
	seedSubscriptionResetSub(t, &UserSubscription{Id: 9503, UserId: 401, PlanId: plan.Id, AmountTotal: 3000, AmountUsed: 1100, StartTime: now - 3500, EndTime: activeEnd, Status: "active", LastResetTime: now - 3600, NextResetTime: now + 10})
	seedSubscriptionResetSub(t, &UserSubscription{Id: 9504, UserId: 402, PlanId: plan.Id, AmountTotal: 3000, AmountUsed: 1200, StartTime: now - 3400, EndTime: activeEnd, Status: "active", LastResetTime: now - 3600, NextResetTime: now + 10})
	seedSubscriptionResetSub(t, &UserSubscription{Id: 9505, UserId: 403, PlanId: plan.Id, AmountTotal: 3000, AmountUsed: 1300, StartTime: now - 7200, EndTime: now - 1, Status: "active", LastResetTime: now - 3600, NextResetTime: now - 10})
	seedSubscriptionResetSub(t, &UserSubscription{Id: 9506, UserId: 404, PlanId: plan.Id, AmountTotal: 3000, AmountUsed: 1400, StartTime: now - 3600, EndTime: activeEnd, Status: "cancelled", LastResetTime: now - 3600, NextResetTime: now + 10})

	result, err := AdminResetPlanSubscriptions(plan.Id, true)

	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, 3, result.MatchedCount)
	assert.Equal(t, 3, result.ResetCount)
	assert.Equal(t, 2, result.UserCount)
	assert.Equal(t, []int{401, 402}, result.AffectedUserIds)
	for _, id := range []int{9502, 9503, 9504} {
		sub := getSubscriptionResetSub(t, id)
		assert.Zero(t, sub.AmountUsed)
		assert.Zero(t, sub.LastResetTime)
		assert.Zero(t, sub.NextResetTime)
	}
	assert.EqualValues(t, 1300, getSubscriptionResetSub(t, 9505).AmountUsed)
	assert.EqualValues(t, 1400, getSubscriptionResetSub(t, 9506).AmountUsed)
}

func TestAdminResetPlanSubscriptionsNoMatchSucceeds(t *testing.T) {
	truncateTables(t)

	plan := &SubscriptionPlan{
		Id:            9601,
		Title:         "Empty",
		PriceAmount:   10,
		DurationUnit:  SubscriptionDurationMonth,
		DurationValue: 1,
		TotalAmount:   1000,
	}
	seedSubscriptionResetPlan(t, plan)

	result, err := AdminResetPlanSubscriptions(plan.Id, true)

	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Zero(t, result.MatchedCount)
	assert.Zero(t, result.ResetCount)
	assert.Zero(t, result.UserCount)
	assert.Empty(t, result.AffectedUserIds)
}

func setSubscriptionWalletOverflowSnapshotNull(t *testing.T, id int) {
	t.Helper()
	require.NoError(t, DB.Model(&UserSubscription{}).Where("id = ?", id).Update("allow_wallet_overflow", nil).Error)
	require.Nil(t, getSubscriptionWalletOverflowSnapshot(t, id))
}

func getSubscriptionWalletOverflowSnapshot(t *testing.T, id int) *bool {
	t.Helper()
	var row struct {
		AllowWalletOverflow *bool
	}
	require.NoError(t, DB.Model(&UserSubscription{}).Select("allow_wallet_overflow").Where("id = ?", id).Scan(&row).Error)
	return row.AllowWalletOverflow
}

// Rows created before allow_wallet_overflow existed hold NULL. Consumption and reset
// writes must leave the column untouched instead of persisting the bool zero value,
// which would silently turn legacy subscriptions strict.
func TestSubscriptionWritesKeepLegacyNullWalletOverflowSnapshot(t *testing.T) {
	truncateTables(t)

	now := GetDBTimestamp()
	plan := &SubscriptionPlan{
		Id:                  9701,
		Title:               "Legacy",
		PriceAmount:         10,
		DurationUnit:        SubscriptionDurationMonth,
		DurationValue:       1,
		TotalAmount:         1000,
		QuotaResetPeriod:    SubscriptionResetDaily,
		AllowWalletOverflow: common.GetPointer(true),
	}
	seedSubscriptionResetPlan(t, plan)
	InvalidateSubscriptionPlanCache(plan.Id)
	t.Cleanup(func() { InvalidateSubscriptionPlanCache(plan.Id) })

	end := now + 30*24*3600
	// 9702 has no reset schedule yet, so pre-consume first initialises it and then consumes.
	seedSubscriptionResetSub(t, &UserSubscription{Id: 9702, UserId: 701, PlanId: plan.Id, AmountTotal: 1000, AmountUsed: 100, StartTime: now, EndTime: end, Status: "active"})
	// 9703 is due for the periodic reset.
	seedSubscriptionResetSub(t, &UserSubscription{Id: 9703, UserId: 702, PlanId: plan.Id, AmountTotal: 1000, AmountUsed: 400, StartTime: now - 3*86400, EndTime: end, Status: "active", LastResetTime: now - 2*86400, NextResetTime: now - 10})
	// 9704 is reset by an administrator.
	seedSubscriptionResetSub(t, &UserSubscription{Id: 9704, UserId: 703, PlanId: plan.Id, AmountTotal: 1000, AmountUsed: 500, StartTime: now, EndTime: end, Status: "active", LastResetTime: now, NextResetTime: now + 86400})
	for _, id := range []int{9702, 9703, 9704} {
		setSubscriptionWalletOverflowSnapshotNull(t, id)
	}

	result, err := PreConsumeUserSubscription("req-legacy-null", 701, "gpt-test", 0, 200)
	require.NoError(t, err)
	assert.Equal(t, 9702, result.UserSubscriptionId)
	sub := getSubscriptionResetSub(t, 9702)
	assert.EqualValues(t, 300, sub.AmountUsed)
	assert.Positive(t, sub.NextResetTime)
	assert.Nil(t, getSubscriptionWalletOverflowSnapshot(t, 9702))

	require.NoError(t, PostConsumeUserSubscriptionDelta(9702, 50))
	assert.EqualValues(t, 350, getSubscriptionResetSub(t, 9702).AmountUsed)
	assert.Nil(t, getSubscriptionWalletOverflowSnapshot(t, 9702))

	resetCount, err := ResetDueSubscriptions(10)
	require.NoError(t, err)
	assert.Equal(t, 1, resetCount)
	assert.Zero(t, getSubscriptionResetSub(t, 9703).AmountUsed)
	assert.Nil(t, getSubscriptionWalletOverflowSnapshot(t, 9703))

	_, err = AdminResetUserSubscriptionsByPlan(703, plan.Id, true)
	require.NoError(t, err)
	assert.Zero(t, getSubscriptionResetSub(t, 9704).AmountUsed)
	assert.Nil(t, getSubscriptionWalletOverflowSnapshot(t, 9704))
}

func TestUserActiveSubscriptionsAllowWalletOverflowFollowsLivePlan(t *testing.T) {
	truncateTables(t)

	now := GetDBTimestamp()
	strict := common.GetPointer(false)
	allowed := common.GetPointer(true)
	cases := []struct {
		name          string
		planExists    bool
		planSetting   *bool // nil stores NULL on the plan row
		snapshot      *bool // nil stores NULL on the subscription row
		inactiveOnly  bool
		expectAllowed bool
	}{
		{name: "plan allows over strict snapshot", planExists: true, planSetting: allowed, snapshot: strict, expectAllowed: true},
		{name: "plan unset over strict snapshot", planExists: true, planSetting: nil, snapshot: strict, expectAllowed: true},
		{name: "plan disallows over permissive snapshot", planExists: true, planSetting: strict, snapshot: allowed, expectAllowed: false},
		{name: "plan missing with NULL snapshot", snapshot: nil, expectAllowed: true},
		{name: "plan missing with strict snapshot", snapshot: strict, expectAllowed: false},
		{name: "only inactive strict subscriptions", planExists: true, planSetting: strict, snapshot: strict, inactiveOnly: true, expectAllowed: true},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			userId := 710 + i
			planId := 9710 + i
			subId := 9720 + i
			if tc.planExists {
				seedSubscriptionResetPlan(t, &SubscriptionPlan{Id: planId, Title: tc.name, DurationUnit: SubscriptionDurationMonth, DurationValue: 1, AllowWalletOverflow: tc.planSetting})
				InvalidateSubscriptionPlanCache(planId)
				t.Cleanup(func() { InvalidateSubscriptionPlanCache(planId) })
			}
			sub := &UserSubscription{Id: subId, UserId: userId, PlanId: planId, AmountTotal: 1000, StartTime: now - 60, EndTime: now + 86400, Status: "active", AllowWalletOverflow: tc.snapshot != nil && *tc.snapshot}
			if tc.inactiveOnly {
				sub.Status = "cancelled"
			}
			seedSubscriptionResetSub(t, sub)
			if tc.snapshot == nil {
				setSubscriptionWalletOverflowSnapshotNull(t, subId)
			}

			got, err := UserActiveSubscriptionsAllowWalletOverflow(userId)
			require.NoError(t, err)
			assert.Equal(t, tc.expectAllowed, got)
		})
	}

	// An admin switching the plan to strict applies on the next request, even when the
	// plan is still held in the plan cache.
	userId, planId := 790, 9790
	seedSubscriptionResetPlan(t, &SubscriptionPlan{Id: planId, Title: "Toggle", DurationUnit: SubscriptionDurationMonth, DurationValue: 1, AllowWalletOverflow: allowed})
	InvalidateSubscriptionPlanCache(planId)
	t.Cleanup(func() { InvalidateSubscriptionPlanCache(planId) })
	seedSubscriptionResetSub(t, &UserSubscription{Id: 9791, UserId: userId, PlanId: planId, AmountTotal: 1000, StartTime: now - 60, EndTime: now + 86400, Status: "active", AllowWalletOverflow: true})
	_, err := GetSubscriptionPlanById(planId)
	require.NoError(t, err)
	got, err := UserActiveSubscriptionsAllowWalletOverflow(userId)
	require.NoError(t, err)
	assert.True(t, got)
	require.NoError(t, DB.Model(&SubscriptionPlan{}).Where("id = ?", planId).Update("allow_wallet_overflow", false).Error)
	got, err = UserActiveSubscriptionsAllowWalletOverflow(userId)
	require.NoError(t, err)
	assert.False(t, got)
}

// seedUsageSubscriptions creates a plan and two active subscriptions of user 1:
// subscription 11 ends first and has total 1000, 12 has total 500.
func seedUsageSubscriptions(t *testing.T, resetPeriod string) *SubscriptionPlan {
	t.Helper()
	plan := &SubscriptionPlan{Id: 5, Title: "Usage", DurationUnit: SubscriptionDurationMonth, DurationValue: 1, TotalAmount: 1000, QuotaResetPeriod: resetPeriod}
	seedSubscriptionResetPlan(t, plan)
	InvalidateSubscriptionPlanCache(plan.Id)
	now := GetDBTimestamp()
	seedSubscriptionResetSub(t, &UserSubscription{Id: 11, UserId: 1, PlanId: plan.Id, AmountTotal: 1000, StartTime: now - 60, EndTime: now + 86400, Status: "active", LastResetTime: now - 60, NextResetTime: now + 3600})
	seedSubscriptionResetSub(t, &UserSubscription{Id: 12, UserId: 1, PlanId: plan.Id, AmountTotal: 500, StartTime: now - 60, EndTime: now + 2*86400, Status: "active", LastResetTime: now - 60, NextResetTime: now + 3600})
	t.Cleanup(func() { forgetActiveSubscriptions(1) })
	return plan
}

func usedOf(t *testing.T, id int) int64 {
	t.Helper()
	return getSubscriptionResetSub(t, id).AmountUsed
}

// The charge before a request and its settlement stay within the totals, fill
// the subscription that ends first, and count once, with many requests of one
// subscriber at a time; a plan reset touches exactly the active subscriptions.
func TestSubscriptionUsageDatabaseMatrix(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			useUsageDB(t, dialect)
			plan := seedUsageSubscriptions(t, SubscriptionResetDaily)

			const requests, amount = 20, int64(100)
			var charged, refused sync.Map
			var wg sync.WaitGroup
			for i := range requests {
				wg.Go(func() {
					result, err := PreConsumeUserSubscription(fmt.Sprintf("parallel-%d", i), 1, "m", 0, amount)
					if err != nil {
						refused.Store(i, err)
						return
					}
					charged.Store(i, result.UserSubscriptionId)
				})
			}
			wg.Wait()
			perSubscription := map[int]int{}
			charged.Range(func(_, id any) bool { perSubscription[id.(int)]++; return true })
			assert.Equal(t, map[int]int{11: 10, 12: 5}, perSubscription)
			refused.Range(func(_, err any) bool {
				assert.ErrorIs(t, err.(error), ErrSubscriptionQuotaInsufficient)
				return true
			})
			assert.Equal(t, [2]int64{1000, 500}, [2]int64{usedOf(t, 11), usedOf(t, 12)})
			var records int64
			require.NoError(t, DB.Model(&SubscriptionPreConsumeRecord{}).Count(&records).Error)
			assert.EqualValues(t, 15, records)

			// Asking again for a charged request returns its charge.
			charged.Range(func(i, id any) bool {
				again, err := PreConsumeUserSubscription(fmt.Sprintf("parallel-%d", i), 1, "m", 0, amount)
				require.NoError(t, err)
				assert.Equal(t, id, again.UserSubscriptionId)
				assert.Equal(t, amount, again.PreConsumed)
				return false
			})
			assert.Equal(t, [2]int64{1000, 500}, [2]int64{usedOf(t, 11), usedOf(t, 12)})

			// Settlement: a refund, all of an amount, the part that fits, nothing.
			require.NoError(t, PostConsumeUserSubscriptionDelta(12, -300))
			applied, err := ConsumeUserSubscriptionUpTo(12, 200)
			require.NoError(t, err)
			assert.EqualValues(t, 200, applied)
			applied, err = ConsumeUserSubscriptionUpTo(12, 250)
			require.NoError(t, err)
			assert.EqualValues(t, 100, applied)
			applied, err = ConsumeUserSubscriptionUpTo(12, 1)
			require.NoError(t, err)
			assert.Zero(t, applied)
			assert.ErrorIs(t, PostConsumeUserSubscriptionDelta(12, 1), ErrSubscriptionTotalExceeded)
			require.NoError(t, PostConsumeUserSubscriptionDelta(12, -900))
			assert.Zero(t, usedOf(t, 12), "a refund stops at 0")

			// The new day of subscription 11 has come: the charge starts it.
			now := GetDBTimestamp()
			require.NoError(t, DB.Model(&UserSubscription{}).Where("id = 11").Updates(map[string]any{"last_reset_time": now - 2*86400, "next_reset_time": now - 1}).Error)
			result, err := PreConsumeUserSubscription("new-day", 1, "m", 0, amount)
			require.NoError(t, err)
			assert.Equal(t, SubscriptionPreConsumeResult{UserSubscriptionId: 11, PreConsumed: 100, AmountTotal: 1000, AmountUsedAfter: 100, PlanId: plan.Id, PlanTitle: "Usage"}, *result)
			started := getSubscriptionResetSub(t, 11)
			assert.EqualValues(t, 100, started.AmountUsed)
			assert.Greater(t, started.NextResetTime, now)

			// A plan reset: 13 ends before the next day, 14 has ended, 15 is another plan's.
			nextDay := calcNextResetTime(time.Unix(now, 0), plan, 0)
			seedSubscriptionResetSub(t, &UserSubscription{Id: 13, UserId: 2, PlanId: plan.Id, AmountUsed: 7, EndTime: max(now+30, nextDay-1), Status: "active", LastResetTime: 1, NextResetTime: 1})
			seedSubscriptionResetSub(t, &UserSubscription{Id: 14, UserId: 3, PlanId: plan.Id, AmountUsed: 7, EndTime: now - 1, Status: "active"})
			seedSubscriptionResetSub(t, &UserSubscription{Id: 15, UserId: 4, PlanId: 6, AmountUsed: 7, EndTime: now + 86400, Status: "active"})
			kept := getSubscriptionResetSub(t, 11).NextResetTime
			reset, err := AdminResetPlanSubscriptions(plan.Id, false)
			require.NoError(t, err)
			assert.Equal(t, [2]int{3, 2}, [2]int{reset.ResetCount, reset.UserCount})
			assert.Equal(t, []int{1, 2}, reset.AffectedUserIds)
			assert.Equal(t, [5]int64{0, 0, 0, 7, 7}, [5]int64{usedOf(t, 11), usedOf(t, 12), usedOf(t, 13), usedOf(t, 14), usedOf(t, 15)})
			assert.Equal(t, kept, getSubscriptionResetSub(t, 11).NextResetTime, "the period stays")
			_, err = AdminResetPlanSubscriptions(plan.Id, true)
			require.NoError(t, err)
			renewed, ending := getSubscriptionResetSub(t, 12), getSubscriptionResetSub(t, 13)
			assert.InDelta(t, nextDay, renewed.NextResetTime, 86400)
			assert.InDelta(t, now, renewed.LastResetTime, 60)
			if ending.EndTime < nextDay {
				assert.Equal(t, [2]int64{0, 0}, [2]int64{ending.LastResetTime, ending.NextResetTime}, "no reset after the end")
			}

			// Stripe has been paid for three more hours: the reset in four falls in
			// the grace after them. Another gateway's subscription ends at the same
			// time and is paid until then.
			require.NoError(t, DB.Model(plan).Updates(map[string]any{"quota_reset_period": SubscriptionResetCustom, "quota_reset_custom_seconds": 4 * 3600}).Error)
			InvalidateSubscriptionPlanCache(plan.Id)
			resets := map[int]bool{21: false, 22: false, 23: true}
			for id, source := range map[int]string{21: subscriptionSourceStripe, 22: subscriptionSourceRenewal, 23: "order"} {
				seedSubscriptionResetSub(t, &UserSubscription{Id: id, UserId: 5, PlanId: plan.Id, AmountTotal: 100, AmountUsed: 7, Source: source, StartTime: now, EndTime: now + 3*3600 + stripeChargeGrace, Status: "active"})
			}
			for name, reset := range map[string]func() error{
				"plan": func() error { _, err := AdminResetPlanSubscriptions(plan.Id, true); return err },
				"user": func() error { _, err := AdminResetUserSubscriptionsByPlan(5, plan.Id, true); return err },
			} {
				require.NoError(t, DB.Model(&UserSubscription{}).Where("user_id = ?", 5).Updates(map[string]any{"last_reset_time": 1, "next_reset_time": 1}).Error)
				require.NoError(t, reset())
				for id, again := range resets {
					sub := getSubscriptionResetSub(t, id)
					assert.Zero(t, sub.AmountUsed)
					assert.Equal(t, again, sub.NextResetTime != 0, "%s %s", name, sub.Source)
					assert.Equal(t, again, sub.LastResetTime != 0, "%s %s", name, sub.Source)
				}
			}
		})
	}
}

// A plan whose reset period became longer, or never, leaves subscriptions with
// a reset time that passes without a reset. They keep their usage and get the
// reset time of the plan as it is now: a time left in the past would bring them
// back to the task without end, ahead of those whose reset is due.
func TestDueSubscriptionsFollowALongerResetPeriod(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			useUsageDB(t, dialect)
			now := GetDBTimestamp()
			lastReset, end := now-3600, now+90*86400
			plans := map[int]*SubscriptionPlan{
				31: {QuotaResetPeriod: SubscriptionResetNever},
				32: {QuotaResetPeriod: SubscriptionResetCustom, QuotaResetCustomSeconds: 30 * 86400},
				33: {QuotaResetPeriod: SubscriptionResetCustom, QuotaResetCustomSeconds: 120 * 86400}, // after the end
				34: {QuotaResetPeriod: SubscriptionResetCustom, QuotaResetCustomSeconds: 1800},
			}
			for id, plan := range plans {
				plan.Id, plan.Title, plan.DurationUnit, plan.DurationValue, plan.TotalAmount = id, "Reset", SubscriptionDurationMonth, 3, 100
				seedSubscriptionResetPlan(t, plan)
				InvalidateSubscriptionPlanCache(id)
			}
			for i, planId := range []int{31, 31, 32, 32, 33, 34} {
				seedSubscriptionResetSub(t, &UserSubscription{
					Id: i + 1, UserId: 1, PlanId: planId, AmountTotal: 100, AmountUsed: 40, Status: "active",
					StartTime: lastReset, EndTime: end, LastResetTime: lastReset, NextResetTime: now - 60 + int64(i),
				})
			}

			calls := 0
			for ; calls < 10; calls++ {
				changed, err := ResetDueSubscriptions(2)
				require.NoError(t, err)
				if changed < 2 {
					break
				}
			}
			assert.Equal(t, 3, calls, "the task ends once the six subscriptions are done")
			for id, want := range map[int][3]int64{
				1: {40, lastReset, 0},
				2: {40, lastReset, 0},
				3: {40, lastReset, lastReset + 30*86400},
				4: {40, lastReset, lastReset + 30*86400},
				5: {40, lastReset, 0},
				6: {0, lastReset + 2*1800, lastReset + 3*1800},
			} {
				sub := getSubscriptionResetSub(t, id)
				assert.Equal(t, want, [3]int64{sub.AmountUsed, sub.LastResetTime, sub.NextResetTime}, "subscription %d", id)
			}
		})
	}
}

// The subscription is read before the transaction, whose last statement before
// COMMIT takes the only lock on its row. The settlement has nothing else in its
// transaction, which only tells whether a lost connection leaves the result open.
func TestSubscriptionChargeLocksTheRowLast(t *testing.T) {
	faults := useFaultyDB(t)
	seedUsageSubscriptions(t, SubscriptionResetNever)
	faults.set(nil)
	_, err := PreConsumeUserSubscription("order", 1, "m", 0, 100)
	require.NoError(t, err)
	statements := func() (verbs []string) {
		for _, step := range faults.ran("") {
			verb, _, _ := strings.Cut(step, " ")
			if table := strings.Split(step, "`"); len(table) > 1 {
				verb += " " + table[1]
			}
			verbs = append(verbs, verb)
		}
		return verbs
	}
	verbs := statements()
	assert.Equal(t, []string{"begin", "INSERT subscription_pre_consume_records", "UPDATE user_subscriptions", "commit"}, verbs[len(verbs)-4:])
	for _, verb := range verbs[:len(verbs)-4] {
		assert.True(t, strings.HasPrefix(verb, "SELECT"), verb)
	}
	faults.set(nil)
	_, err = ConsumeUserSubscriptionUpTo(11, 50)
	require.NoError(t, err)
	require.NoError(t, PostConsumeUserSubscriptionDelta(11, -20))
	charge := []string{"begin", "UPDATE user_subscriptions", "commit"}
	assert.Equal(t, slices.Concat(charge, charge), statements())
	assert.EqualValues(t, 130, usedOf(t, 11))
}

// A database error is never "no active subscription", and a request is charged
// once whichever answer gets lost.
func TestPreConsumeUserSubscriptionFailures(t *testing.T) {
	previousPauses := unknownPreConsumePauses
	unknownPreConsumePauses = []time.Duration{0}
	t.Cleanup(func() { unknownPreConsumePauses = previousPauses })
	const readSubscriptions, chargeRow = "AS db_now FROM", "UPDATE `user_subscriptions`"
	always := func(part string, lostAnswer bool, err error) func(string, bool) error {
		return func(step string, done bool) error {
			if done == lostAnswer && strings.Contains(step, part) {
				return err
			}
			return nil
		}
	}
	for _, tc := range []struct {
		name    string
		fault   func(string, bool) error
		wantErr error
	}{
		{name: "deadlock", fault: failOnce(chargeRow, false, &mysqldriver.MySQLError{Number: 1213})},
		{name: "connection lost while reading", fault: failOnce(readSubscriptions, false, mysqldriver.ErrInvalidConn)},
		{name: "connection lost before COMMIT", fault: failOnce("commit", false, mysqldriver.ErrInvalidConn)},
		{name: "answer to COMMIT lost", fault: failOnce("commit", true, mysqldriver.ErrInvalidConn)},
		{name: "lock wait timeout while reading", fault: always(readSubscriptions, false, &mysqldriver.MySQLError{Number: 1205}), wantErr: &mysqldriver.MySQLError{Number: 1205}},
		{name: "every connection lost while reading", fault: always(readSubscriptions, false, mysqldriver.ErrInvalidConn), wantErr: mysqldriver.ErrInvalidConn},
		{name: "no answer to any COMMIT", fault: always("commit", false, mysqldriver.ErrInvalidConn), wantErr: mysqldriver.ErrInvalidConn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			faults := useFaultyDB(t)
			seedUsageSubscriptions(t, SubscriptionResetNever)
			faults.set(tc.fault)
			result, err := PreConsumeUserSubscription("request", 1, "m", 0, 100)
			faults.set(nil)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				assert.NotErrorIs(t, err, ErrNoActiveSubscription)
				assert.NotErrorIs(t, err, ErrSubscriptionQuotaInsufficient)
				assert.Zero(t, usedOf(t, 11))
				return
			}
			require.NoError(t, err)
			assert.Equal(t, 11, result.UserSubscriptionId)
			assert.EqualValues(t, 100, result.PreConsumed)
			assert.EqualValues(t, 100, usedOf(t, 11))
		})
	}

	// The charge arrived, its answers did not, and the request failed.
	faults := useFaultyDB(t)
	seedUsageSubscriptions(t, SubscriptionResetNever)
	chargeWithoutAnswer := func(requestId string) {
		t.Helper()
		committed := false
		faults.set(func(step string, done bool) error {
			if committed || step == "commit" && done {
				committed = true
				return mysqldriver.ErrInvalidConn
			}
			return nil
		})
		_, err := PreConsumeUserSubscription(requestId, 1, "m", 0, 100)
		faults.set(nil)
		require.ErrorIs(t, err, mysqldriver.ErrInvalidConn)
		require.EqualValues(t, 100, usedOf(t, 11))
	}
	unknownPreConsumePauses = []time.Duration{50 * time.Millisecond}
	chargeWithoutAnswer("later")
	require.Eventually(t, func() bool { return usedOf(t, 11) == 0 }, 10*time.Second, 5*time.Millisecond, "the charge of a failed request was not given back")

	// The server stops before the next look: it looks at once, and logs a
	// charge that it cannot tell anything about yet.
	require.Eventually(t, func() bool { return len(openUnknownPreConsumes()) == 0 }, 10*time.Second, time.Millisecond)
	unknownPreConsumePauses = []time.Duration{time.Hour}
	chargeWithoutAnswer("at-exit")
	unknownPreConsumesMu.Lock()
	unknownPreConsumes["at-exit"].since = time.Now().Add(-time.Hour)
	unknownPreConsumesMu.Unlock()
	<-SaveUsageDuringShutdown()(10 * time.Second)
	assert.Zero(t, usedOf(t, 11))
	chargeWithoutAnswer("too-late")
	logs := captureSystemLog(t, func() { <-SaveUsageDuringShutdown()(time.Millisecond) })
	assert.Contains(t, logs, "cannot find out whether request too-late of user 1 was charged 100 to a subscription, please check")
	assert.Empty(t, openUnknownPreConsumes())
}

// The answer whether a user has a subscription needs no database while it is
// fresh, and this node forgets it when it changes a subscription of the user.
func TestHasActiveUserSubscriptionCache(t *testing.T) {
	faults := useFaultyDB(t)
	require.NoError(t, DB.Create(&User{Id: 1, Username: "sub-cache", AffCode: "subcache"}).Error)
	plan := &SubscriptionPlan{Id: 5, Title: "Cache", DurationUnit: SubscriptionDurationMonth, DurationValue: 1, TotalAmount: 1000}
	seedSubscriptionResetPlan(t, plan)
	forgetActiveSubscriptions(1)
	t.Cleanup(func() { forgetActiveSubscriptions(1) })
	has := func(wantQueries int) bool {
		t.Helper()
		faults.set(nil)
		active, err := HasActiveUserSubscription(1)
		require.NoError(t, err)
		assert.Len(t, faults.ran("user_subscriptions"), wantQueries)
		return active
	}
	assert.False(t, has(1))
	assert.False(t, has(0))
	_, err := AdminBindSubscription(1, plan.Id, "")
	require.NoError(t, err)
	assert.True(t, has(1), "assigned on this node")
	assert.True(t, has(0))
	var sub UserSubscription
	require.NoError(t, DB.First(&sub).Error)
	_, err = AdminInvalidateUserSubscription(sub.Id)
	require.NoError(t, err)
	assert.False(t, has(1), "cancelled on this node")

	// An answer never outlives the nearest end of a subscription.
	require.NoError(t, DB.Create(&UserSubscription{UserId: 1, PlanId: plan.Id, Status: "active", EndTime: time.Now().Unix() + 2}).Error)
	forgetActiveSubscriptions(1)
	assert.True(t, has(1))
	known, found, _ := activeSubscriptions().Get(1)
	require.True(t, found)
	assert.LessOrEqual(t, known.validUntil.Unix(), time.Now().Unix()+2)

	// The answer of a query that started before a change is not kept.
	known.validUntil = time.Now()
	faults.set(func(step string, done bool) error {
		if done && strings.Contains(step, "user_subscriptions") {
			forgetActiveSubscriptions(1)
		}
		return nil
	})
	_, err = HasActiveUserSubscription(1)
	require.NoError(t, err)
	_, found, _ = activeSubscriptions().Get(1)
	assert.False(t, found)
}

// The group of a user with several plans is that of a plan that runs, and the one
// from before the first when the last has ended, whatever the order in which they
// end and are renewed.
func TestUserGroupFollowsTheRunningPlans(t *testing.T) {
	test := func(t *testing.T) {
		vip := &SubscriptionPlan{Title: "vip", PriceAmount: 10, DurationUnit: SubscriptionDurationMonth, DurationValue: 1, UpgradeGroup: "vip", MaxPurchasePerUser: 2}
		svip := &SubscriptionPlan{Title: "svip", PriceAmount: 50, DurationUnit: SubscriptionDurationMonth, DurationValue: 1, UpgradeGroup: "svip"}
		require.NoError(t, DB.Create(vip).Error)
		require.NoError(t, DB.Create(svip).Error)
		group := func(t *testing.T, userId int) string {
			t.Helper()
			var user User
			require.NoError(t, DB.Select("group").First(&user, userId).Error)
			return user.Group
		}
		// buy has a new user of the group default buy vip through Stripe.
		buy := func(t *testing.T) (*SubscriptionOrder, int) {
			t.Helper()
			user := createMoneyUser(t, 0)
			require.NoError(t, DB.Model(user).Update("group", "default").Error)
			order := &SubscriptionOrder{UserId: user.Id, PlanId: vip.Id, Money: 10, TradeNo: "first_" + common.GetRandomString(12), PaymentMethod: PaymentMethodStripe, PaymentProvider: PaymentProviderStripe, Status: common.TopUpStatusPending}
			require.NoError(t, order.Insert())
			require.NoError(t, CompleteSubscriptionOrder(order.TradeNo, "", PaymentProviderStripe, ""))
			require.Equal(t, "vip", group(t, user.Id))
			return order, user.Id
		}
		renew := func(t *testing.T, order *SubscriptionOrder) {
			t.Helper()
			require.NoError(t, RenewStripeSubscription(order, StripeRenewal{InvoiceId: "in_" + common.GetRandomString(12), PlanId: vip.Id, Money: 10}))
		}
		assign := func(t *testing.T, userId int) {
			t.Helper()
			_, err := AdminBindSubscription(userId, svip.Id, "")
			require.NoError(t, err)
			require.Equal(t, "svip", group(t, userId))
		}
		// end lets the oldest running subscription of the user to plan end.
		end := func(t *testing.T, userId int, plan *SubscriptionPlan) {
			t.Helper()
			var sub UserSubscription
			require.NoError(t, DB.Where("user_id = ? AND plan_id = ? AND status = ?", userId, plan.Id, "active").Order("id").First(&sub).Error)
			require.NoError(t, DB.Model(&sub).Update("end_time", GetDBTimestamp()-1).Error)
			_, err := ExpireDueSubscriptions(100)
			require.NoError(t, err)
		}

		t.Run("a renewal leaves the group of a plan bought since", func(t *testing.T) {
			order, userId := buy(t)
			assign(t, userId)
			renew(t, order)
			assert.Equal(t, "svip", group(t, userId))
			end(t, userId, vip)
			assert.Equal(t, "svip", group(t, userId))
			end(t, userId, svip)
			assert.Equal(t, "vip", group(t, userId), "the renewed plan still runs")
			end(t, userId, vip)
			assert.Equal(t, "default", group(t, userId))
		})
		t.Run("a renewal leaves the group an administrator chose", func(t *testing.T) {
			order, userId := buy(t)
			require.NoError(t, DB.Model(&User{}).Where("id = ?", userId).Update("group", "enterprise").Error)
			renew(t, order)
			assert.Equal(t, "enterprise", group(t, userId))
			end(t, userId, vip)
			end(t, userId, vip)
			assert.Equal(t, "enterprise", group(t, userId))
		})
		t.Run("the plan bought last ends first", func(t *testing.T) {
			_, userId := buy(t)
			assign(t, userId)
			end(t, userId, svip)
			assert.Equal(t, "vip", group(t, userId))
			end(t, userId, vip)
			assert.Equal(t, "default", group(t, userId))
		})
		t.Run("both end while no node checks", func(t *testing.T) {
			_, userId := buy(t)
			assign(t, userId)
			now := GetDBTimestamp()
			require.NoError(t, DB.Model(&UserSubscription{}).Where("user_id = ? AND plan_id = ?", userId, svip.Id).Update("end_time", now-20).Error)
			require.NoError(t, DB.Model(&UserSubscription{}).Where("user_id = ? AND plan_id = ?", userId, vip.Id).Update("end_time", now-10).Error)
			_, err := ExpireDueSubscriptions(100)
			require.NoError(t, err)
			assert.Equal(t, "default", group(t, userId))
		})
		t.Run("an administrator takes a plan back while another runs", func(t *testing.T) {
			_, userId := buy(t)
			assign(t, userId)
			var sub UserSubscription
			require.NoError(t, DB.Where("user_id = ? AND plan_id = ?", userId, svip.Id).First(&sub).Error)
			_, err := AdminInvalidateUserSubscription(sub.Id)
			require.NoError(t, err)
			assert.Equal(t, "vip", group(t, userId))
			end(t, userId, vip)
			assert.Equal(t, "default", group(t, userId))
		})
		t.Run("a renewal is not another purchase", func(t *testing.T) {
			order, userId := buy(t)
			renew(t, order)
			renew(t, order)
			bought, err := CountUserSubscriptionsByPlan(userId, vip.Id)
			require.NoError(t, err)
			assert.EqualValues(t, 1, bought)
			again := &SubscriptionOrder{UserId: userId, PlanId: vip.Id, Money: 10, TradeNo: "again_" + common.GetRandomString(12), PaymentMethod: PaymentMethodStripe, PaymentProvider: PaymentProviderStripe, Status: common.TopUpStatusPending}
			require.NoError(t, again.Insert())
			assert.NoError(t, CompleteSubscriptionOrder(again.TradeNo, "", PaymentProviderStripe, ""), "the second of two purchases")
		})
	}
	models := []any{&User{}, &Log{}, &TopUp{}, &SubscriptionPlan{}, &SubscriptionOrder{}, &UserSubscription{}, &BonusGrant{}, &InviteReward{}, &InviteCommission{}}
	t.Run("sqlite", func(t *testing.T) {
		// A file: the settlement of a subscription needs a second connection.
		_, params, _ := strings.Cut(common.SQLitePath, "?")
		db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "groups.db")+"?"+params), &gorm.Config{})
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
		test(t)
	})
	for _, dialect := range []string{"mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			sqlDB, err := useInviteTestDatabase(t, dialect, "", models...).DB()
			require.NoError(t, err)
			sqlDB.SetMaxOpenConns(4)
			test(t)
		})
	}
}
