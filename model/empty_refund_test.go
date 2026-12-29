package model

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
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

// What is refunded follows the old refund site for the log rows this gateway
// writes, except for what the user did not pay from the wallet, requests that
// are no text generation and requests that got an answer.
func TestEmptyRefundQuota(t *testing.T) {
	const wallet = `"billing_source":"wallet"`
	const chat = `"request_path":"/v1/chat/completions"`
	on := operation_setting.EmptyRefundSetting{RefundRefused: true, RefundAborted: true, ExcludedModels: "\n My-Model \n"}
	const answered, empty = `,"admin_info":{"answered":true}`, `,"admin_info":{"answered":false}`
	const completed = `,"stream_status":{"status":"ok","end_reason":"done","response_status":"completed"}`
	for _, tc := range []struct {
		name, model, other string
		tokenId            int
		quota              int64
		skip               string // with both switches on
		offSkip            string // with both switches off
	}{
		{"empty answer", "chat-model", `{` + wallet + `,` + chat + `}`, 1, 100, "", ""},
		{"playground", "chat-model", `{` + wallet + `,"request_path":"/pg/chat/completions"}`, 0, 100, "", ""},
		{"gemini", "text-model", `{` + wallet + `,"request_path":"/v1beta/models/text-model:streamGenerateContent"}`, 1, 100, "", ""},
		{"row of an old version", "chat-model", ``, 1, 100, "", ""},
		{"upstream reported no candidates", "text-model", `{` + wallet + `,` + chat + `,"admin_info":{"reject_reason":"gemini_empty_candidates"}}`, 1, 100, "", ""},
		{"connection to the upstream cut", "chat-model", `{` + wallet + `,` + chat + `,"stream_status":{"status":"error","end_reason":"scanner_error"}}`, 1, 100, "", ""},
		{"refused", "messages-model", `{` + wallet + `,"request_path":"/v1/messages","admin_info":{"reject_reason":"claude_stop_reason=refusal"}}`, 1, 100, "", EmptyRefundSkipRefused},
		{"content filter", "chat-model", `{` + wallet + `,` + chat + `,"admin_info":{"reject_reason":"openai_finish_reason=content_filter"}}`, 1, 100, "", EmptyRefundSkipRefused},
		{"prompt blocked", "text-model", `{` + wallet + `,` + chat + `,"admin_info":{"reject_reason":"gemini_block_reason=SAFETY"}}`, 1, 100, "", EmptyRefundSkipRefused},
		{"client left", "chat-model", `{` + wallet + `,` + chat + `,"stream_status":{"status":"error","end_reason":"client_gone"}}`, 1, 100, "", EmptyRefundSkipAborted},
		{"client left, seen by a ping", "chat-model", `{` + wallet + `,` + chat + `,"stream_status":{"status":"error","end_reason":"ping_fail"}}`, 1, 100, "", EmptyRefundSkipAborted},
		{"free group", "chat-model", `{"billing_source":"free_group",` + chat + `}`, 1, 0, EmptyRefundSkipNotCharged, EmptyRefundSkipNotCharged},
		{"channel test", "chat-model", `{` + chat + `}`, 0, 0, EmptyRefundSkipNotCharged, EmptyRefundSkipNotCharged},
		{"subscription", "chat-model", `{"billing_source":"subscription","wallet_quota_deducted":0,` + chat + `}`, 1, 0, EmptyRefundSkipSubscription, EmptyRefundSkipSubscription},
		{"subscription that ran out", "chat-model", `{"billing_source":"subscription","wallet_quota_deducted":30,` + chat + `}`, 1, 30, "", ""},
		{"embedding by path", "vector-model", `{` + wallet + `,"request_path":"/v1/embeddings"}`, 1, 0, EmptyRefundSkipModel, EmptyRefundSkipModel},
		{"embedding by name", "text-embedding-model", ``, 1, 0, EmptyRefundSkipModel, EmptyRefundSkipModel},
		{"image model in a chat", "flux-model", `{` + wallet + `,` + chat + `}`, 1, 0, EmptyRefundSkipModel, EmptyRefundSkipModel},
		{"excluded model", "vendor/my-model-1", `{` + wallet + `,` + chat + `}`, 1, 0, EmptyRefundSkipModel, EmptyRefundSkipModel},
		{"tool call", "chat-model", `{` + wallet + `,` + chat + `,"tool_use":{"calls":1,"step":1}}`, 1, 0, EmptyRefundSkipAnswered, EmptyRefundSkipAnswered},
		{"output the usage does not count", "chat-model", `{` + wallet + `,` + chat + answered + `}`, 1, 0, EmptyRefundSkipAnswered, EmptyRefundSkipAnswered},
		{"no output", "chat-model", `{` + wallet + `,` + chat + empty + `}`, 1, 100, "", ""},
		{"image of a hosted tool", "chat-model", `{` + wallet + `,"request_path":"/v1/responses","tool_surcharges":[{"name":"image_generation","count":1,"price":150}]}`, 1, 0, EmptyRefundSkipAnswered, EmptyRefundSkipAnswered},
		{"hosted search without an answer", "chat-model", `{` + wallet + `,"request_path":"/v1/responses","tool_surcharges":[{"name":"web_search","count":1,"price":10}]}`, 1, 100, "", ""},
		{"image chat model, old row", "vendor/chat-model-image", `{` + wallet + `,` + chat + `}`, 1, 0, EmptyRefundSkipModel, EmptyRefundSkipModel},
		{"image chat model without an image", "vendor/chat-model-image", `{` + wallet + `,` + chat + empty + `}`, 1, 100, "", ""},
		{"websocket, old row", "chat-model", `{` + wallet + `,"request_path":"/v1/responses"` + completed + `}`, 1, 0, EmptyRefundSkipAnswered, EmptyRefundSkipAnswered},
		{"websocket, empty answer", "chat-model", `{` + wallet + `,"request_path":"/v1/responses"` + completed + empty + `}`, 1, 100, "", ""},
		{"websocket, cancelled by the client", "chat-model", `{` + wallet + `,"request_path":"/v1/responses","stream_status":{"status":"ok","end_reason":"done","response_status":"cancelled"}` + empty + `}`, 1, 100, "", EmptyRefundSkipAborted},
		{"client left, seen by a write", "chat-model", `{` + wallet + `,"request_path":"/v1/responses","stream_status":{"status":"error","end_reason":"handler_stop"}}`, 1, 100, "", EmptyRefundSkipAborted},
		{"upstream failure", "chat-model", `{` + wallet + `,"request_path":"/v1/responses","stream_status":{"status":"error","end_reason":"handler_stop","response_status":"failed"}}`, 1, 100, "", ""},
		{"tool result without an answer", "chat-model", `{` + wallet + `,` + chat + `,"tool_use":{"results":1,"step":2}}`, 1, 100, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := Log{Quota: 100, PromptTokens: 10, TokenId: tc.tokenId, ModelName: tc.model, Other: tc.other, RequestId: "20261225a"}
			if strings.HasPrefix(tc.name, "websocket") {
				log.RequestId += "-ws-0"
			}
			quota, skip := emptyRefundQuota(&log, on)
			assert.Equal(t, tc.quota, quota)
			assert.Equal(t, tc.skip, skip)
			off := operation_setting.EmptyRefundSetting{ExcludedModels: on.ExcludedModels}
			_, skip = emptyRefundQuota(&log, off)
			assert.Equal(t, tc.offSkip, skip)

			// Who closed a request only after a long wait gave up on a silent
			// model. The wait changes nothing else.
			off.AbortedWaitSeconds = 30
			for useTime, want := range map[int]string{0: tc.offSkip, 29: tc.offSkip, 30: strings.TrimSuffix(tc.offSkip, EmptyRefundSkipAborted), 83: strings.TrimSuffix(tc.offSkip, EmptyRefundSkipAborted)} {
				log.UseTime = useTime
				_, skip = emptyRefundQuota(&log, off)
				assert.Equal(t, want, skip, "%d seconds", useTime)
			}
		})
	}
}

// The daily limit starts over at 00:00 in Beijing whatever TZ is set.
func TestBeijingDayStart(t *testing.T) {
	const midnight = 1798214400 // 2026-12-26 00:00:00 +08:00
	assert.EqualValues(t, midnight-86400, BeijingDayStart(midnight-1))
	assert.EqualValues(t, midnight, BeijingDayStart(midnight))
}

func TestEmptyRefund(t *testing.T) {
	models := []any{&User{}, &TopUp{}, &Redemption{}, &BonusGrant{}, &InviteReward{}, &InviteCommission{}, &Option{}, &SystemTask{}, &UserSubscription{}, &EmptyRefund{}, &EmptyRefundLog{}, &OutageRefund{}}
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			setupBonusTest(t)
			if dialect == "sqlite" {
				_, params, _ := strings.Cut(common.SQLitePath, "?")
				db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "refund.db")+"?"+params), &gorm.Config{})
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
				// With the logs in it; on SQLite they are in a database of their own.
				sqlDB, err := useInviteTestDatabase(t, dialect, "", append(models, &Log{})...).DB()
				require.NoError(t, err)
				sqlDB.SetMaxOpenConns(8)
				previousLogDB, previousLogType := LOG_DB, common.LogDatabaseType()
				LOG_DB = DB
				common.SetLogDatabaseType(common.DatabaseType(dialect))
				t.Cleanup(func() {
					LOG_DB = previousLogDB
					common.SetLogDatabaseType(previousLogType)
				})
			}
			require.NoError(t, DB.AutoMigrate(models...), "a second start migrates nothing")
			previous := operation_setting.GetEmptyRefundSetting()
			t.Cleanup(func() { operation_setting.SetEmptyRefundSetting(previous) })
			ctx := context.Background()
			now := common.GetTimestamp()
			setup := func(t *testing.T, limit int64) User {
				t.Helper()
				for _, table := range models {
					require.NoError(t, DB.Session(&gorm.Session{AllowGlobalUpdate: true}).Unscoped().Delete(table).Error)
				}
				require.NoError(t, LOG_DB.Exec("DELETE FROM logs").Error)
				operation_setting.SetEmptyRefundSetting(operation_setting.EmptyRefundSetting{Enabled: true, MaxDays: 90, DailyLimitQuota: limit, RefundRefused: true, RefundAborted: true})
				return createReserveTestUser(t, 1000)
			}
			empty := func(t *testing.T, userId int, age int64, quota int) {
				t.Helper()
				require.NoError(t, LOG_DB.Create(&Log{UserId: userId, CreatedAt: now - age, Type: LogTypeConsume, ModelName: "chat-model", PromptTokens: 10, Quota: quota, TokenId: 1,
					RequestId: fmt.Sprintf("r-%d-%d", userId, age), Other: `{"billing_source":"wallet","request_path":"/v1/chat/completions"}`}).Error)
			}

			t.Run("the limit takes the oldest first and leaves the rest", func(t *testing.T) {
				user := setup(t, 100)
				require.NoError(t, DB.Model(&User{}).Where("id = ?", user.Id).Updates(map[string]any{"used_quota": 500, "wallet_spent_quota": 500}).Error)
				empty(t, user.Id, 400, 60)
				empty(t, user.Id, 300, 101)
				empty(t, user.Id, 200, 50)
				empty(t, user.Id, 100, 40)
				empty(t, user.Id, 3*24*60*60, 5)
				scan, err := ScanEmptyRefund(ctx, user.Id, 2)
				require.NoError(t, err)
				assert.Equal(t, []int64{100, 2, 1, 1, 100}, []int64{scan.Quota, int64(scan.Count), int64(scan.DeferredCount), int64(scan.TooLargeCount), scan.Remaining})
				states := []string{}
				for _, item := range scan.Items {
					states = append(states, item.State)
				}
				assert.Equal(t, []string{"ok", "deferred", "too_large", "ok"}, states, "newest first")

				// Made after the search: it waits for the next one.
				empty(t, user.Id, 0, 1)
				refund, changed, err := RefundEmptyResponses(ctx, user.Id, scan.Since, scan.Until, 99)
				require.NoError(t, err)
				assert.Nil(t, refund, "another sum than the user confirmed")
				assert.EqualValues(t, 100, changed.Quota)
				assert.Equal(t, 1000, getUserQuotaFromDB(t, user.Id))

				refund, _, err = RefundEmptyResponses(ctx, user.Id, scan.Since, scan.Until, 100)
				require.NoError(t, err)
				require.NotNil(t, refund)
				var credited User
				require.NoError(t, DB.Take(&credited, user.Id).Error)
				assert.Equal(t, []int64{1100, 400, 500}, []int64{int64(credited.Quota), int64(credited.UsedQuota), int64(credited.WalletSpentQuota)}, "ordinary balance: the bonus ledger does not move")
				scan, err = ScanEmptyRefund(ctx, user.Id, 2)
				require.NoError(t, err)
				assert.Equal(t, []int64{0, 0, 1, 0}, []int64{scan.Quota, int64(scan.Count), int64(scan.DeferredCount), scan.Remaining}, "nothing twice, and the day's limit is used up")

				var log Log
				require.NoError(t, LOG_DB.Where("user_id = ? AND type = ?", user.Id, LogTypeRefund).Take(&log).Error)
				assert.Equal(t, 100, log.Quota)
				recharged, err := GetUserRechargeQuota(user.Id)
				require.NoError(t, err)
				assert.Zero(t, recharged, "a refund is no recharge")
			})

			t.Run("a client that gave up after a long wait gets its money back", func(t *testing.T) {
				user := setup(t, 1000)
				setting := operation_setting.GetEmptyRefundSetting()
				setting.RefundAborted, setting.AbortedWaitSeconds = false, 30
				operation_setting.SetEmptyRefundSetting(setting)
				for age, useTime := range map[int64]int{100: 5, 90: 29, 80: 40, 70: 83} {
					empty(t, user.Id, age, useTime)
					require.NoError(t, LOG_DB.Model(&Log{}).Where("request_id = ?", fmt.Sprintf("r-%d-%d", user.Id, age)).
						Updates(map[string]any{"use_time": useTime, "other": `{"billing_source":"wallet","request_path":"/v1/chat/completions","stream_status":{"status":"error","end_reason":"client_gone"}}`}).Error)
				}
				scan, err := ScanEmptyRefund(ctx, user.Id, 1)
				require.NoError(t, err)
				assert.Equal(t, []int64{40 + 83, 2, 2}, []int64{scan.Quota, int64(scan.Count), int64(scan.Skipped[EmptyRefundSkipAborted])})
				refund, _, err := RefundEmptyResponses(ctx, user.Id, scan.Since, scan.Until, scan.Quota)
				require.NoError(t, err)
				require.NotNil(t, refund)
				assert.Equal(t, 1000+40+83, getUserQuotaFromDB(t, user.Id))
			})

			t.Run("a search goes past what is never refunded", func(t *testing.T) {
				user := setup(t, 1000)
				page, found, read := emptyRefundPageSize, emptyRefundScanLimit, emptyRefundReadLimit
				t.Cleanup(func() { emptyRefundPageSize, emptyRefundScanLimit, emptyRefundReadLimit = page, found, read })
				emptyRefundPageSize, emptyRefundScanLimit, emptyRefundReadLimit = 2, 3, 8
				for i := range 5 {
					empty(t, user.Id, int64(200-i), 10)
				}
				require.NoError(t, LOG_DB.Model(&Log{}).Where("user_id = ?", user.Id).Update("model_name", "text-embedding-model").Error)
				empty(t, user.Id, 50, 7)
				scan, err := ScanEmptyRefund(ctx, user.Id, 1)
				require.NoError(t, err)
				assert.Equal(t, []int64{7, 5}, []int64{scan.Quota, int64(scan.Skipped[EmptyRefundSkipModel])})
				assert.False(t, scan.Truncated)

				// Four more refundable ones: the search stops at the page that
				// reaches the limit, and the rest follows once these are paid.
				for i := range 4 {
					empty(t, user.Id, int64(40-i), 7)
				}
				scan, err = ScanEmptyRefund(ctx, user.Id, 1)
				require.NoError(t, err)
				assert.Equal(t, []int64{21, 1}, []int64{scan.Quota, map[bool]int64{true: 1}[scan.Truncated]})
				refund, _, err := RefundEmptyResponses(ctx, user.Id, scan.Since, scan.Until, scan.Quota)
				require.NoError(t, err)
				require.NotNil(t, refund)
				emptyRefundReadLimit = 100
				scan, err = ScanEmptyRefund(ctx, user.Id, 1)
				require.NoError(t, err)
				assert.Equal(t, int64(14), scan.Quota)
			})

			t.Run("the owner refunds all of a user without the limits", func(t *testing.T) {
				user, other := setup(t, 100), createReserveTestUser(t, 1000)
				setting := operation_setting.GetEmptyRefundSetting()
				setting.StartTime, setting.RefundRefused = now-1000, false
				operation_setting.SetEmptyRefundSetting(setting)
				page, found, read := emptyRefundPageSize, emptyRefundScanLimit, emptyRefundReadLimit
				t.Cleanup(func() { emptyRefundPageSize, emptyRefundScanLimit, emptyRefundReadLimit = page, found, read })
				emptyRefundPageSize, emptyRefundScanLimit, emptyRefundReadLimit = 2, 2, 3
				empty(t, user.Id, 400*24*60*60, 300)
				for i := range int64(4) {
					empty(t, user.Id, 500-i, 101)
				}
				empty(t, user.Id, 50, 7)
				require.NoError(t, LOG_DB.Model(&Log{}).Where("quota = 7").Update("other", `{"billing_source":"wallet","request_path":"/v1/messages","admin_info":{"reject_reason":"claude_stop_reason=refusal"}}`).Error)
				empty(t, other.Id, 90, 11)
				require.NoError(t, DB.Create(&EmptyRefund{UserId: user.Id, Status: EmptyRefundStatusGranted, Quota: 5, LogCount: 1, CreatedAt: now - 2000, LegacyCode: common.GetPointer(strings.Repeat("a", 32))}).Error)
				for i, code := range []Redemption{
					{Key: strings.Repeat("a", 32), Name: user.Username + "-12251830", Status: common.RedemptionCodeStatusUsed},
					{Key: strings.Repeat("b", 32), Name: user.Username + "-10010830", Status: common.RedemptionCodeStatusUsed},
					{Key: strings.Repeat("c", 32), Name: user.Username + "-10010831", Status: common.RedemptionCodeStatusDisabled}, // never redeemed
					{Key: strings.Repeat("d", 32), Name: user.Username + "-2-10010830", Status: common.RedemptionCodeStatusUsed},   // of another user
				} {
					code.Name, code.Quota = emptyRefundCodePrefix+code.Name, 20+i
					require.NoError(t, DB.Create(&code).Error)
				}

				preview, err := RefundAllOfUser(user.Username, true, false)
				require.NoError(t, err)
				assert.Equal(t, EmptyRefundUser{
					UserId: user.Id, Username: user.Username,
					EmptyRefundSum: EmptyRefundSum{RefundCount: 3, LogCount: 5, Quota: 704},
					BeforeStart:    EmptyRefundSum{LogCount: 1, Quota: 300},
					FirstAt:        now - 400*24*60*60, LastAt: now - 497,
					Models:       map[string]EmptyRefundSum{"chat-model": {LogCount: 5, Quota: 704}},
					Skipped:      map[string]int{EmptyRefundSkipRefused: 1},
					Earlier:      EmptyRefundTotals{UserCount: 1, EmptyRefundSum: EmptyRefundSum{RefundCount: 1, LogCount: 1, Quota: 5}},
					UnknownCodes: EmptyRefundSum{RefundCount: 1, Quota: 21},
				}, preview)
				assert.Equal(t, 1000, getUserQuotaFromDB(t, user.Id), "a preview pays nothing")

				paid, err := RefundAllOfUser(user.Username, false, true)
				require.NoError(t, err)
				assert.Equal(t, []int64{4, 404, 0}, []int64{paid.LogCount, paid.Quota, paid.BeforeStart.LogCount})
				assert.Equal(t, 1404, getUserQuotaFromDB(t, user.Id))
				paid, err = RefundAllOfUser(user.Username, true, true)
				require.NoError(t, err)
				assert.Equal(t, []int64{1, 300, 404 + 5}, []int64{paid.LogCount, paid.Quota, paid.Earlier.Quota}, "only what was left out before")
				paid, err = RefundAllOfUser(user.Username, true, true)
				require.NoError(t, err)
				assert.Zero(t, paid.LogCount, "nothing twice")
				assert.Equal(t, []int{1704, 1000}, []int{getUserQuotaFromDB(t, user.Id), getUserQuotaFromDB(t, other.Id)})

				_, err = RefundAllOfUser("nobody of this name", true, true)
				assert.ErrorContains(t, err, "nobody of this name")

				// Older logs copied here later have higher ids.
				empty(t, user.Id, 40, 9)
				empty(t, user.Id, 500*24*60*60, 8)
				require.NoError(t, LOG_DB.Create(slices.Repeat([]Log{{UserId: other.Id, CreatedAt: now - 500*24*60*60, Type: LogTypeConsume}}, 1000)).Error)
				setting.StartTime = 0
				operation_setting.SetEmptyRefundSetting(setting)
				_, err = RefundAllOfUser(user.Username, false, true)
				assert.ErrorContains(t, err, "start time", "it cannot leave out what was before")
				paid, err = RefundAllOfUser(user.Username, true, true)
				require.NoError(t, err)
				assert.Equal(t, []int64{2, 17, 2, now - 500*24*60*60, now - 40}, []int64{paid.LogCount, paid.Quota, paid.BeforeStart.LogCount, paid.FirstAt, paid.LastAt})
			})

			t.Run("a service failure is refunded in full and compensated once", func(t *testing.T) {
				payer, subscriber := setup(t, 100), createReserveTestUser(t, 1000)
				failedOnly, banned, other := createReserveTestUser(t, 1000), createReserveTestUser(t, 1000), createReserveTestUser(t, 1000)
				require.NoError(t, DB.Model(&User{}).Where("id = ?", banned.Id).Update("status", common.UserStatusDisabled).Error)
				require.NoError(t, DB.Model(&User{}).Where("id IN ?", []int{payer.Id, subscriber.Id}).Update("used_quota", 9000).Error)
				subs := []UserSubscription{
					{UserId: subscriber.Id, Status: "active", EndTime: now + 1000, AmountTotal: 5000, AmountUsed: 700, LastResetTime: now - 5000},
					{UserId: subscriber.Id, Status: "active", EndTime: now + 1000, AmountTotal: 5000, AmountUsed: 60, LastResetTime: now - 100},
				}
				require.NoError(t, DB.Create(&subs).Error)
				call := func(user User, name string, age int64, quota int, other string) {
					t.Helper()
					require.NoError(t, LOG_DB.Create(&Log{UserId: user.Id, CreatedAt: now - age, Type: LogTypeConsume, ModelName: name, PromptTokens: 10, CompletionTokens: 5, Quota: quota,
						TokenId: 1, RequestId: common.GetRandomString(12), Other: other}).Error)
				}
				const wallet = `{"billing_source":"wallet","request_path":"/v1/messages"}`
				call(payer, "[Key]claude-a", 2000, 300, wallet)
				call(payer, "[Key]claude-b", 1000, 40, wallet) // the last second
				empty(t, payer.Id, 1500, 11)
				require.NoError(t, LOG_DB.Model(&Log{}).Where("quota = 11").Update("model_name", "[Key]claude-a").Error)
				call(payer, "[Key]claude-a", 999, 5, wallet)
				call(payer, "[Key]claude-a", 2001, 5, wallet)
				call(payer, "[Key]gemini", 1500, 5, wallet)
				call(payer, "claude-a", 1500, 5, wallet)
				call(subscriber, "[Key]claude-a", 1600, 90, fmt.Sprintf(`{"billing_source":"subscription","subscription_id":%d,"subscription_consumed":70,"wallet_quota_deducted":20}`, subs[0].Id))
				call(subscriber, "[Key]claude-a", 1600, 50, fmt.Sprintf(`{"billing_source":"subscription","subscription_id":%d,"subscription_consumed":50,"wallet_quota_deducted":0}`, subs[1].Id))
				call(subscriber, "[Key]claude-a", 1600, 80, `{"billing_source":"free_group"}`)
				call(banned, "[Key]claude-a", 1600, 70, wallet)
				call(payer, "[Key]claude-video", 1600, 500, `{"is_task":true,"task_id":"t"}`)
				require.NoError(t, LOG_DB.Create(&Log{UserId: failedOnly.Id, CreatedAt: now - 1200, Type: LogTypeError, ModelName: "[Key]claude-a"}).Error)
				require.NoError(t, LOG_DB.Create(&Log{UserId: other.Id, CreatedAt: now - 1200, Type: LogTypeConsume, ModelName: "[Key]claude-a", Quota: 60}).Error) // a channel test
				operation_setting.SetEmptyRefundSetting(operation_setting.EmptyRefundSetting{Enabled: true, MaxDays: 90, DailyLimitQuota: 100})
				self, _, err := RefundEmptyResponses(ctx, payer.Id, now-1501, now-1499, 11)
				require.NoError(t, err)
				require.NotNil(t, self)

				quotas := func() []int {
					var users []User
					require.NoError(t, DB.Order("id").Find(&users).Error)
					list := []int{}
					for _, user := range users {
						list = append(list, user.Quota, user.UsedQuota)
					}
					return list
				}
				spec := OutageRefundSpec{ModelPrefix: "[Key]claude", Since: now - 2000, Until: now - 1000, Bonus: 25}
				want := []OutageRefundUser{
					{UserId: payer.Id, Username: payer.Username, LogCount: 2, Quota: 340, Bonus: 25},
					{UserId: subscriber.Id, Username: subscriber.Username, LogCount: 1, Quota: 20, SubscriptionQuota: 70, Bonus: 25},
				}
				before := quotas()
				for _, apply := range []bool{false, true} {
					var paid []OutageRefundUser
					result, err := RefundOutage(spec, apply, func(user OutageRefundUser) { paid = append(paid, user) })
					require.NoError(t, err)
					assert.Equal(t, want, paid)
					assert.Equal(t, OutageRefundResult{Models: map[string]int{"[Key]claude-a": 5, "[Key]claude-b": 1}, Users: 2, Compensated: 2, LogCount: 3, Quota: 360, SubscriptionQuota: 70, Bonus: 50,
						RefundedBefore: 1, Tasks: 1, SubscriptionOver: 1, Blocked: 1, FailedOnly: 1}, result)
					if !apply {
						assert.Equal(t, before, quotas(), "a preview pays nothing")
					}
				}
				after := []int{1011 + 365, 8989 - 340, 1045, 9000 - 90, 1000, 0, 1000, 0, 1000, 0}
				assert.Equal(t, after, quotas())
				var used []int64
				require.NoError(t, DB.Model(&UserSubscription{}).Order("id").Pluck("amount_used", &used).Error)
				assert.Equal(t, []int64{630, 60}, used)
				var log Log
				require.NoError(t, LOG_DB.Where("user_id = ? AND type = ?", subscriber.Id, LogTypeRefund).Take(&log).Error)
				assert.Equal(t, 45, log.Quota)

				// Another run, also with other times that overlap, pays only what
				// is new, and whoever only failed when asked to.
				call(payer, "[Key]claude-a", 1300, 7, wallet)
				spec.Since, spec.IncludeFailed = now-1700, true
				result, err := RefundOutage(spec, true, func(OutageRefundUser) {})
				require.NoError(t, err)
				assert.Equal(t, []int64{2, 1, 2, 1, 7, 25}, []int64{int64(result.Users), int64(result.Compensated), int64(result.CompensatedBefore), int64(result.LogCount), result.Quota, result.Bonus})
				after[0], after[1], after[4] = after[0]+7, after[1]-7, 1025
				assert.Equal(t, after, quotas())

				// The user cannot have them refunded again, and the page's limit of
				// the day does not count them.
				require.NoError(t, LOG_DB.Model(&Log{}).Where("user_id = ? AND type = ?", payer.Id, LogTypeConsume).Update("completion_tokens", 0).Error)
				scan, err := ScanEmptyRefund(ctx, payer.Id, 1)
				require.NoError(t, err)
				assert.Equal(t, []int64{4, 20, 89, 1}, []int64{int64(scan.Count), scan.Quota, scan.Remaining, int64(scan.TooLargeCount)}, "only the five requests outside of it")
			})

			t.Run("parallel refunds of a service failure pay once", func(t *testing.T) {
				user := setup(t, 1000)
				for i := range int64(5) {
					empty(t, user.Id, 100+i, 10)
				}
				var wait sync.WaitGroup
				for range 6 {
					wait.Go(func() {
						_, err := RefundOutage(OutageRefundSpec{ModelPrefix: "chat", Since: now - 1000, Until: now, Bonus: 30}, true, func(OutageRefundUser) {})
						assert.NoError(t, err)
					})
					wait.Go(func() {
						_, _, err := RefundEmptyResponses(ctx, user.Id, now-1000, now, 50)
						assert.NoError(t, err)
					})
				}
				wait.Wait()
				assert.Equal(t, 1000+50+30, getUserQuotaFromDB(t, user.Id))
			})

			t.Run("logs copied to another database stay refunded", func(t *testing.T) {
				user := setup(t, 1000)
				empty(t, user.Id, 100, 70)
				empty(t, user.Id, 90, 5)
				refund, _, err := RefundEmptyResponses(ctx, user.Id, now-1000, now-95, 70)
				require.NoError(t, err)
				require.NotNil(t, refund)
				var logs []Log
				require.NoError(t, LOG_DB.Where("user_id = ? AND type = ?", user.Id, LogTypeConsume).Find(&logs).Error)
				require.NoError(t, LOG_DB.Exec("DELETE FROM logs").Error)
				// The second one is there twice.
				for i, log := range append(logs, logs...) {
					log.Id = 500_000 + i
					if log.Quota == 5 || i < 2 {
						require.NoError(t, LOG_DB.Create(&log).Error)
					}
				}
				scan, err := ScanEmptyRefund(ctx, user.Id, 1)
				require.NoError(t, err)
				assert.Equal(t, []int64{5, 1}, []int64{scan.Quota, int64(scan.Count)})
			})

			t.Run("parallel refunds pay once", func(t *testing.T) {
				user := setup(t, 1000)
				for i := range 5 {
					empty(t, user.Id, int64(100+i), 10)
				}
				var wait sync.WaitGroup
				var mu sync.Mutex
				paid := 0
				for range 6 {
					wait.Go(func() {
						refund, _, err := RefundEmptyResponses(ctx, user.Id, now-1000, now, 50)
						assert.NoError(t, err)
						if refund != nil {
							mu.Lock()
							paid++
							mu.Unlock()
						}
					})
				}
				wait.Wait()
				assert.Equal(t, 1, paid)
				assert.Equal(t, 1050, getUserQuotaFromDB(t, user.Id))
			})

			t.Run("parallel refunds stay within the day's limit, with those of the old site", func(t *testing.T) {
				user := setup(t, 100)
				today := BeijingDayStart(now)
				for i, old := range []EmptyRefund{
					{Status: EmptyRefundStatusGranted, Quota: 40, CreatedAt: today},
					{Status: EmptyRefundStatusRevoked, Quota: 100, CreatedAt: today},
					{Status: EmptyRefundStatusGranted, Quota: 100, CreatedAt: today - 1},
				} {
					old.UserId, old.LegacyCode = user.Id, common.GetPointer(fmt.Sprintf("OLD%d", i))
					require.NoError(t, DB.Create(&old).Error)
				}
				var wait sync.WaitGroup
				for i := range int64(6) {
					empty(t, user.Id, 100+i, 25)
				}
				for i := range int64(6) {
					wait.Go(func() {
						_, _, err := RefundEmptyResponses(ctx, user.Id, now-100-i, now-100-i, 25)
						assert.NoError(t, err)
					})
				}
				wait.Wait()
				assert.Equal(t, 1050, getUserQuotaFromDB(t, user.Id), "two of the six fit into the 60 that are left")
			})

			t.Run("a refund taken back once stays refunded", func(t *testing.T) {
				user := setup(t, 1000)
				empty(t, user.Id, 100, 70)
				refund, _, err := RefundEmptyResponses(ctx, user.Id, now-1000, now, 70)
				require.NoError(t, err)
				_, err = RevokeEmptyRefund(refund.Id, 9, common.RoleAdminUser)
				require.NoError(t, err)
				_, err = RevokeEmptyRefund(refund.Id, 9, common.RoleAdminUser)
				assert.EqualError(t, err, "The refund was already taken back")
				assert.Equal(t, 1000, getUserQuotaFromDB(t, user.Id))
				scan, err := ScanEmptyRefund(ctx, user.Id, 1)
				require.NoError(t, err)
				assert.Zero(t, scan.Count)
				assert.EqualValues(t, 1000, scan.Remaining, "a refund taken back does not count for the limit")
				records, sums, err := ListEmptyRefunds(0, EmptyRefundFilter{Keyword: user.Username}, 0, 10)
				require.NoError(t, err)
				require.Len(t, records, 1)
				assert.Equal(t, []string{user.Username, EmptyRefundStatusRevoked}, []string{records[0].Username, records[0].Status})
				assert.Equal(t, EmptyRefundSums{Revoked: EmptyRefundSum{RefundCount: 1, LogCount: 1, Quota: 70}}, sums)
				overview, err := GetEmptyRefundOverview(now)
				require.NoError(t, err)
				assert.Equal(t, EmptyRefundTotals{}, overview.Total)
				assert.Empty(t, overview.TopUsers)

				// The money of an imported refund is in its code.
				for code, status := range map[string]int{"OPEN": common.RedemptionCodeStatusEnabled, "USED": common.RedemptionCodeStatusUsed, "GONE": 0} {
					imported := EmptyRefund{UserId: user.Id, Status: EmptyRefundStatusGranted, Quota: 30, CreatedAt: now, LegacyCode: &code}
					require.NoError(t, DB.Create(&imported).Error)
					if status != 0 {
						require.NoError(t, DB.Create(&Redemption{Key: code, Status: status, Quota: 30}).Error)
					}
					_, err = RevokeEmptyRefund(imported.Id, 9, common.RoleAdminUser)
					if code == "USED" {
						assert.EqualError(t, err, "The redemption code of this refund was already redeemed")
						continue
					}
					require.NoError(t, err)
				}
				_, err = Redeem("OPEN", user.Id)
				assert.Error(t, err)
				assert.Equal(t, 1000, getUserQuotaFromDB(t, user.Id))
			})

			t.Run("imported refunds are not taken for this site's", func(t *testing.T) {
				const today = 1798214400 + 3600 // 2026-12-26 01:00:00 +08:00
				const day = 24 * 60 * 60
				refunder := setup(t, 1000)
				require.NoError(t, DB.Model(&User{}).Where("id = ?", refunder.Id).Update("used_quota", 100).Error)
				spender := createReserveTestUser(t, 1000)
				require.NoError(t, DB.Model(&User{}).Where("id = ?", spender.Id).Update("used_quota", 100_000).Error)
				gone := spender.Id + 1000
				codes := 0
				add := func(userId int, imported bool, status string, age int64, quota int64) {
					t.Helper()
					refund := EmptyRefund{UserId: userId, Status: status, Quota: quota, LogCount: int(quota / 10), CreatedAt: today - age}
					if imported {
						codes++
						refund.LegacyCode = common.GetPointer(fmt.Sprintf("CODE%d", codes))
					}
					require.NoError(t, DB.Create(&refund).Error)
				}
				add(refunder.Id, false, EmptyRefundStatusGranted, 60, 200)
				add(refunder.Id, false, EmptyRefundStatusGranted, 10*day, 300)
				add(refunder.Id, false, EmptyRefundStatusGranted, 40*day, 400)
				add(refunder.Id, false, EmptyRefundStatusRevoked, 60, 990)
				add(refunder.Id, true, EmptyRefundStatusGranted, 60, 70)
				add(spender.Id, false, EmptyRefundStatusGranted, 60, 50)
				add(spender.Id, false, EmptyRefundStatusGranted, 2*60*60, 10) // before midnight in Beijing
				add(spender.Id, true, EmptyRefundStatusGranted, 100*day, 5000)
				add(spender.Id, true, EmptyRefundStatusRevoked, 100*day, 980)
				add(gone, false, EmptyRefundStatusGranted, 45*day, 20)

				totals := func(users, refunds, quota int64) EmptyRefundTotals {
					return EmptyRefundTotals{UserCount: users, EmptyRefundSum: EmptyRefundSum{RefundCount: refunds, LogCount: quota / 10, Quota: quota}}
				}
				used := map[int]*int64{refunder.Id: common.GetPointer[int64](1000), spender.Id: common.GetPointer[int64](100_060), gone: nil}
				names := map[int]string{refunder.Id: refunder.Username, spender.Id: spender.Username}
				top := func(userId int, refunds, quota int64) EmptyRefundTopUser {
					return EmptyRefundTopUser{UserId: userId, Username: names[userId], EmptyRefundSum: totals(0, refunds, quota).EmptyRefundSum, UsedBeforeRefunds: used[userId]}
				}
				overview, err := GetEmptyRefundOverview(today)
				require.NoError(t, err)
				assert.Equal(t, totals(2, 2, 250), overview.Site.Today, "the old site's refund of today is not this site's")
				assert.Equal(t, totals(3, 6, 980), overview.Site.Total)
				assert.Equal(t, totals(2, 2, 5070), overview.Imported.Total)
				assert.EqualValues(t, today-60, overview.Imported.LastAt)
				assert.Equal(t, []EmptyRefundTopUser{top(refunder.Id, 3, 900), top(spender.Id, 2, 60), top(gone, 1, 20)}, overview.Site.TopUsers)
				assert.Equal(t, []EmptyRefundTopUser{top(refunder.Id, 2, 500), top(spender.Id, 2, 60)}, overview.Site.TopUsers30Days)
				assert.Equal(t, []EmptyRefundTopUser{top(spender.Id, 1, 5000), top(refunder.Id, 1, 70)}, overview.Imported.TopUsers)

				// What scripts have read since before the two were told apart.
				assert.Equal(t, []EmptyRefundTotals{totals(2, 3, 320), totals(3, 8, 6050)}, []EmptyRefundTotals{overview.Today, overview.Total})
				assert.Equal(t, []EmptyRefundTopUser{top(spender.Id, 3, 5060), top(refunder.Id, 4, 970), top(gone, 1, 20)}, overview.TopUsers)
				encoded, err := common.Marshal(map[string]any{"total": overview.Total, "top_user": overview.TopUsers[2]})
				require.NoError(t, err)
				assert.JSONEq(t, fmt.Sprintf(`{"total":{"user_count":3,"refund_count":8,"log_count":605,"quota":6050},
					"top_user":{"user_id":%d,"username":"","refund_count":1,"log_count":2,"quota":20,"used_before_refunds":null}}`, gone), string(encoded))

				site := EmptyRefundSum{RefundCount: 3, LogCount: 90, Quota: 900}
				revoked := EmptyRefundSum{RefundCount: 1, LogCount: 99, Quota: 990}
				imported := EmptyRefundSum{RefundCount: 1, LogCount: 7, Quota: 70}
				for _, tc := range []struct {
					name   string
					filter EmptyRefundFilter
					want   EmptyRefundSums
				}{
					{"one user", EmptyRefundFilter{UserId: refunder.Id}, EmptyRefundSums{Site: site, Imported: imported, Revoked: revoked}},
					{"by name", EmptyRefundFilter{Keyword: refunder.Username}, EmptyRefundSums{Site: site, Imported: imported, Revoked: revoked}},
					{"this site", EmptyRefundFilter{UserId: refunder.Id, Source: EmptyRefundSourceSite}, EmptyRefundSums{Site: site, Revoked: revoked}},
					{"this site, 30 days", EmptyRefundFilter{UserId: refunder.Id, Source: EmptyRefundSourceSite, Since: today - 30*day}, EmptyRefundSums{Site: EmptyRefundSum{RefundCount: 2, LogCount: 50, Quota: 500}, Revoked: revoked}},
					{"imported", EmptyRefundFilter{UserId: refunder.Id, Source: EmptyRefundSourceImported}, EmptyRefundSums{Imported: imported}},
					{"a user who is gone, by id", EmptyRefundFilter{Keyword: fmt.Sprint(gone)}, EmptyRefundSums{Site: EmptyRefundSum{RefundCount: 1, LogCount: 2, Quota: 20}}},
					{"nobody", EmptyRefundFilter{Keyword: "nobody"}, EmptyRefundSums{}},
				} {
					records, sums, err := ListEmptyRefunds(0, tc.filter, 0, 2)
					require.NoError(t, err, tc.name)
					assert.Equal(t, tc.want, sums, tc.name)
					assert.NotNil(t, records, "[] and not null in the answer")
					assert.Len(t, records, int(min(2, sums.Site.RefundCount+sums.Imported.RefundCount+sums.Revoked.RefundCount)), tc.name)
					for _, record := range records {
						assert.Equal(t, names[record.UserId], record.Username, tc.name)
						assert.Equal(t, record.LegacyCode != nil, record.Imported, tc.name)
						assert.Empty(t, record.Code, "the code is its owner's")
					}
				}
			})

			t.Run("the old site's refunds are imported", func(t *testing.T) {
				ignore := func(EmptyRefundImportStep, int, int) {}
				if dialect != "mysql" {
					_, err := ImportEmptyRefunds("refund_system", true, ignore)
					assert.Error(t, err)
					return
				}
				user := setup(t, 1000)
				for i := range 8 {
					empty(t, user.Id, int64(100+i), 10)
				}
				var ids []int
				require.NoError(t, LOG_DB.Model(&Log{}).Order("id").Pluck("id", &ids).Error)
				const old = "empty-refund_import$test"
				require.NoError(t, DB.Exec("DROP DATABASE IF EXISTS `"+old+"`").Error)
				require.NoError(t, DB.Exec("CREATE DATABASE `"+old+"` DEFAULT CHARSET utf8mb4").Error)
				t.Cleanup(func() { DB.Exec("DROP DATABASE `" + old + "`") })
				require.NoError(t, DB.Exec("CREATE TABLE `"+old+"`.refund_records (id BIGINT AUTO_INCREMENT PRIMARY KEY, log_id BIGINT NOT NULL UNIQUE, user_id BIGINT NOT NULL, username VARCHAR(191), refund_quota BIGINT NOT NULL, model_name VARCHAR(191), prompt_tokens BIGINT DEFAULT 0, original_log_time BIGINT, created_at BIGINT NOT NULL, redemption_id BIGINT, redemption_code VARCHAR(32), operator_ip VARCHAR(64), status TINYINT DEFAULT 1, KEY idx_code (redemption_code)) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4").Error)
				require.NoError(t, DB.Exec("CREATE TABLE `"+old+"`.system_settings (k VARCHAR(64) NOT NULL PRIMARY KEY, v VARCHAR(255) NOT NULL, updated_at BIGINT NOT NULL) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4").Error)
				insert := func(logId int, logTime int64, code any, status int) {
					require.NoError(t, DB.Exec("INSERT INTO `"+old+"`.refund_records (log_id, user_id, refund_quota, model_name, original_log_time, created_at, redemption_code, status) VALUES (?, ?, 10, 'chat-model', ?, ?, ?, ?)", logId, user.Id, logTime, now, code, status).Error)
				}
				insert(ids[0], now-100, "CODEA", 1)
				insert(ids[1], now-101, "CODEA", 1)
				insert(ids[2], now-102, nil, 0)
				insert(ids[3]+1000, now-200, "CODEB", 1)
				require.NoError(t, DB.Create(&Redemption{Key: "CODEA", Status: common.RedemptionCodeStatusEnabled, Quota: 20}).Error)
				require.NoError(t, DB.Create(&Redemption{Key: "CODEB", Status: common.RedemptionCodeStatusUsed, Quota: 10}).Error)
				common.OptionMap = map[string]string{}

				insert(ids[3], now-104, "CODEC", 1)
				insert(ids[3]+2000, now-103, "CODEC", 1)
				foreign, err := ImportEmptyRefunds(old, true, ignore)
				require.NoError(t, err)
				assert.Equal(t, 2, foreign.Foreign, "one log id is another request, and one is missing though the logs go back that far")
				var count int64
				require.NoError(t, DB.Model(&EmptyRefund{}).Count(&count).Error)
				assert.Zero(t, count, "nothing is imported then")
				require.NoError(t, DB.Exec("DELETE FROM `"+old+"`.refund_records WHERE redemption_code = 'CODEC'").Error)

				here := EmptyRefund{UserId: user.Id, Status: EmptyRefundStatusGranted, Quota: 21, LogCount: 3, CreatedAt: now - 2*24*60*60}
				require.NoError(t, DB.Create(&here).Error)
				for _, id := range []int{ids[4], ids[6], ids[7]} {
					var log Log
					require.NoError(t, LOG_DB.Take(&log, id).Error)
					require.NoError(t, DB.Create(&EmptyRefundLog{RefundId: here.Id, UserId: user.Id, LogKey: emptyRefundLogKey(log.Id, log.RequestId), RequestId: log.RequestId, LogTime: log.CreatedAt, Quota: 7}).Error)
				}
				insert(ids[4], now-104, "CODED", 1)
				insert(ids[5], now-105, "CODED", 1)
				insert(ids[6], now-106, "CODEE", 1)
				require.NoError(t, DB.Create(&Redemption{Key: "CODEE", Status: common.RedemptionCodeStatusEnabled, Quota: 10, ExpiredTime: now - 60}).Error)
				insert(ids[7], now-107, "CODEF", 1)
				require.NoError(t, DB.Create(&Redemption{Key: "CODEF", Status: common.RedemptionCodeStatusEnabled, Quota: 10}).Error)

				preview, err := ImportEmptyRefunds(old, false, ignore)
				require.NoError(t, err)
				assert.InDelta(t, now-90*24*60*60, preview.StartTime, 60, "without a start time the refund stays off")
				assert.Equal(t, EmptyRefundImport{Refunds: 4, Logs: 5, Quota: 50, PaidTwice: 3, Cleaned: 1, StartTime: preview.StartTime}, preview)
				imported, err := ImportEmptyRefunds(old, true, ignore)
				require.NoError(t, err)
				assert.Equal(t, preview, imported)
				var stored []EmptyRefund
				require.NoError(t, DB.Where("legacy_code IS NOT NULL").Find(&stored).Error)
				requests := map[string][]int64{} // how old they are, by code
				for _, refund := range stored {
					var logs []EmptyRefundLog
					require.NoError(t, DB.Where("refund_id = ?", refund.Id).Order("log_time DESC").Find(&logs).Error)
					assert.Equal(t, []int64{int64(len(logs)), int64(10 * len(logs))}, []int64{int64(refund.LogCount), refund.Quota})
					for _, log := range logs {
						requests[*refund.LegacyCode] = append(requests[*refund.LegacyCode], now-log.LogTime)
					}
				}
				assert.Equal(t, map[string][]int64{"CODEA": {100, 101}, "record-3": {102}, "CODEB": {200}, "CODED": {105}}, requests)
				assert.True(t, operation_setting.GetEmptyRefundSetting().Active())
				scan, err := ScanEmptyRefund(ctx, user.Id, 1)
				require.NoError(t, err)
				assert.Equal(t, []int64{10, 960}, []int64{scan.Quota, scan.Remaining}, "one request is left, and today's old refunds count for the limit")
				assert.Equal(t, 1000, getUserQuotaFromDB(t, user.Id), "no money moves")
				records, _, err := ListEmptyRefunds(user.Id, EmptyRefundFilter{}, 0, 10)
				require.NoError(t, err)
				codes := map[string]bool{}
				for _, record := range records {
					codes[record.Code] = record.CodeUsable
				}
				assert.Equal(t, map[string]bool{"": false, "CODEA": true, "CODEB": false, "CODED": false, "record-3": false}, codes)

				var taken []EmptyRefundTwicePaid
				report := func(user EmptyRefundTwicePaid) { taken = append(taken, user) }
				for _, apply := range []bool{false, true} {
					taken = nil
					require.NoError(t, TakeBackTwicePaidEmptyRefunds(old, apply, report))
					assert.Equal(t, []EmptyRefundTwicePaid{{UserId: user.Id, Username: user.Username, Logs: 2, Quota: 7, CodeQuota: 10}}, taken, "nobody was paid with the code that expired, nor yet with the usable one")
				}
				assert.Equal(t, 993, getUserQuotaFromDB(t, user.Id))
				taken = nil
				require.NoError(t, TakeBackTwicePaidEmptyRefunds(old, true, report))
				assert.Empty(t, taken, "only once")
				require.NoError(t, DB.Take(&here, here.Id).Error)
				assert.Equal(t, EmptyRefund{Id: here.Id, UserId: user.Id, Status: EmptyRefundStatusGranted, Quota: 14, LogCount: 3, CreatedAt: here.CreatedAt}, here, "the rest of the refund stays")
				_, err = Redeem("CODEF", user.Id)
				assert.Error(t, err)
				_, err = RevokeEmptyRefund(here.Id, 9, common.RoleAdminUser)
				require.NoError(t, err)
				assert.Equal(t, 979, getUserQuotaFromDB(t, user.Id))
				scan, err = ScanEmptyRefund(ctx, user.Id, 1)
				require.NoError(t, err)
				assert.Equal(t, 1, scan.Count, "the requests stay refunded")

				require.NoError(t, DB.Exec("UPDATE `"+old+"`.refund_records SET status = 0").Error)
				require.NoError(t, DB.Exec("INSERT INTO `"+old+"`.system_settings VALUES ('log_start_time', ?, 0)", now-500).Error)
				again, err := ImportEmptyRefunds(old, true, ignore)
				require.NoError(t, err)
				assert.Equal(t, EmptyRefundImport{Existing: 4, Revoked: 3, PaidTwice: 2, StartTime: now - 500}, again)
				assert.Equal(t, now-500, operation_setting.GetEmptyRefundSetting().StartTime)
				again, err = ImportEmptyRefunds(old, true, ignore)
				require.NoError(t, err)
				assert.Zero(t, again.StartTime, "it only moves forward")

				// The old site was still writing CODED when it was imported.
				insert(ids[3], now-103, "CODED", 1)
				for _, want := range []EmptyRefundImport{{Existing: 4, Completed: 1, Logs: 1, Quota: 10, PaidTwice: 2}, {Existing: 4, PaidTwice: 2}} {
					again, err = ImportEmptyRefunds(old, true, ignore)
					require.NoError(t, err)
					assert.Equal(t, want, again)
				}
				var completed EmptyRefund
				require.NoError(t, DB.Where("legacy_code = ?", "CODED").Take(&completed).Error)
				assert.Equal(t, []int64{2, 20}, []int64{int64(completed.LogCount), completed.Quota}, "not the request this site had refunded first")
				scan, err = ScanEmptyRefund(ctx, user.Id, 1)
				require.NoError(t, err)
				assert.Zero(t, scan.Count, "nothing the old site refunded can be refunded here")
			})
		})
	}
}
