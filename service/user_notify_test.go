package service

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/system_setting"

	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// A low-balance reminder goes out once, on the charge that takes a wallet or
// subscription balance below the threshold. A balance already below it earns
// nothing more until a top-up lifts it back above the line. The site switch
// and the user's switch both turn reminders off; a user who never chose gets
// them.
func TestQuotaReminderFiresOncePerDrop(t *testing.T) {
	previousEnabled, previousThreshold := common.QuotaRemindEnabled, common.QuotaRemindThreshold
	t.Cleanup(func() {
		common.QuotaRemindEnabled, common.QuotaRemindThreshold = previousEnabled, previousThreshold
	})
	common.QuotaRemindThreshold = 1000
	on, off := true, false
	// changes move the balance from start: negative ones are charges, which
	// may remind; positive ones are top-ups. want holds one entry per charge.
	for _, tc := range []struct {
		name        string
		siteEnabled bool
		setting     dto.UserSetting
		start       int64
		changes     []int64
		want        []bool
	}{
		{
			name:        "never chosen: one reminder per drop, again after a top-up",
			siteEnabled: true,
			start:       1500,
			changes:     []int64{-400, -200, -300, +1500, -1200},
			want:        []bool{false, true, false, true},
		},
		{
			name:        "switched on with its own threshold",
			siteEnabled: true,
			setting:     dto.UserSetting{QuotaWarningEnabled: &on, QuotaWarningThreshold: 5000},
			start:       6000,
			changes:     []int64{-500, -600, -2000},
			want:        []bool{false, true, false},
		},
		{
			name:        "a charge that lands exactly on the threshold does not remind",
			siteEnabled: true,
			start:       1200,
			changes:     []int64{-200, -1},
			want:        []bool{false, true},
		},
		{
			name:        "user switched off",
			siteEnabled: true,
			setting:     dto.UserSetting{QuotaWarningEnabled: &off},
			start:       1500,
			changes:     []int64{-600},
			want:        []bool{false},
		},
		{
			name:    "site switched off",
			setting: dto.UserSetting{QuotaWarningEnabled: &on},
			start:   1500,
			changes: []int64{-600},
			want:    []bool{false},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			common.QuotaRemindEnabled = tc.siteEnabled
			got := make([]bool, 0, len(tc.want))
			balance := tc.start
			for _, change := range tc.changes {
				if change < 0 {
					got = append(got, quotaReminderDue(tc.setting, balance, balance+change))
				}
				balance += change
			}
			assert.Equal(t, tc.want, got)
		})
	}
}

// Channel notices go to every enabled administrator whose channel switch is
// on, in that administrator's saved language. Until an administrator chooses,
// root receives them and other administrators do not; other users never do.
func TestChannelNoticesFollowEachAdministratorsSwitch(t *testing.T) {
	previousDB := model.DB
	previousCache, previousRedis := common.MemoryCacheEnabled, common.RedisEnabled
	previousNotifyLimit := constant.NotifyLimitCount
	previousClient, previousWorker := httpClient, system_setting.WorkerUrl
	fetch := system_setting.GetFetchSetting()
	previousFetch := *fetch
	t.Cleanup(func() {
		model.WaitForChannelReloads()
		model.DB = previousDB
		common.MemoryCacheEnabled, common.RedisEnabled = previousCache, previousRedis
		constant.NotifyLimitCount = previousNotifyLimit
		httpClient, system_setting.WorkerUrl = previousClient, previousWorker
		*fetch = previousFetch
	})
	database, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := database.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, database.AutoMigrate(&model.Channel{}, &model.Ability{}, &model.User{}, &model.SystemTask{}, &model.SystemTaskLock{}))
	model.DB = database
	common.MemoryCacheEnabled, common.RedisEnabled = false, false
	constant.NotifyLimitCount = 100

	var mutex sync.Mutex
	received := map[string][]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload WebhookPayload
		if err := common.DecodeJson(r.Body, &payload); err == nil {
			mutex.Lock()
			recipient := strings.TrimPrefix(r.URL.Path, "/")
			received[recipient] = append(received[recipient], payload.Type+" "+payload.Title)
			mutex.Unlock()
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	httpClient, system_setting.WorkerUrl = server.Client(), ""
	fetch.EnableSSRFProtection = false

	on, off := true, false
	for _, user := range []struct {
		name     string
		role     int
		status   int
		receives *bool
		language string
	}{
		{"root-never-chose", common.RoleRootUser, common.UserStatusEnabled, nil, ""},
		{"root-turned-off", common.RoleRootUser, common.UserStatusEnabled, &off, ""},
		{"admin-never-chose", common.RoleAdminUser, common.UserStatusEnabled, nil, ""},
		{"admin-turned-on", common.RoleAdminUser, common.UserStatusEnabled, &on, "zhCN"},
		{"disabled-admin-turned-on", common.RoleAdminUser, common.UserStatusDisabled, &on, ""},
		{"user-with-switch-stored-on", common.RoleCommonUser, common.UserStatusEnabled, &on, ""},
	} {
		setting, err := common.Marshal(dto.UserSetting{
			NotifyType:           dto.NotifyTypeWebhook,
			WebhookUrl:           server.URL + "/" + user.name,
			ChannelNotifyEnabled: user.receives,
			Language:             user.language,
		})
		require.NoError(t, err)
		require.NoError(t, database.Create(&model.User{Username: user.name, Role: user.role, Status: user.status, Setting: string(setting), AffCode: user.name}).Error)
	}
	channel := &model.Channel{Name: "notice-review", Key: "fixture-key", Type: 1, Status: common.ChannelStatusEnabled, Group: "default", Models: "test-model"}
	require.NoError(t, channel.Insert())

	DisableChannel(types.ChannelError{ChannelId: channel.Id, ChannelName: channel.Name, AutoBan: true}, "upstream failed")
	EnableChannel(channel.Id, "", channel.Name)
	NotifyChannelWatchers(dto.NotifyTypeChannelTest, func(lang string) (string, string) {
		return i18n.Translate(lang, i18n.MsgChannelTestCompletedSubject), i18n.Translate(lang, i18n.MsgChannelTestCompletedContent)
	})

	disabledType := formatNotifyType(channel.Id, common.ChannelStatusAutoDisabled)
	enabledType := formatNotifyType(channel.Id, common.ChannelStatusEnabled)
	assert.Equal(t, map[string][]string{
		"root-never-chose": {
			fmt.Sprintf(`%s Channel "notice-review" (#%d) has been disabled`, disabledType, channel.Id),
			fmt.Sprintf(`%s Channel "notice-review" (#%d) has been enabled`, enabledType, channel.Id),
			"channel_test Channel test completed",
		},
		"admin-turned-on": {
			fmt.Sprintf("%s 通道「notice-review」（#%d）已被禁用", disabledType, channel.Id),
			fmt.Sprintf("%s 通道「notice-review」（#%d）已被启用", enabledType, channel.Id),
			"channel_test 通道测试完成",
		},
	}, received)

	// Root-only notices reach every enabled root user, whatever the channel
	// switch, and no other administrator; the count leaves out notices the
	// per-type limit refused.
	mutex.Lock()
	clear(received)
	mutex.Unlock()
	previousDuration := constant.NotificationLimitDurationMinute
	t.Cleanup(func() { constant.NotificationLimitDurationMinute = previousDuration })
	constant.NotifyLimitCount, constant.NotificationLimitDurationMinute = 1, 10
	// The limit store outlives the test, so each run has its own type.
	notifyType := fmt.Sprintf("fingerprint_test_%d", time.Now().UnixNano())
	render := func(string) (string, string) { return "Root notice", "account 7" }
	assert.Equal(t, 2, NotifyRootUsers(notifyType, render))
	assert.Zero(t, NotifyRootUsers(notifyType, render), "a refused notice is not counted")
	assert.Equal(t, map[string][]string{
		"root-never-chose": {notifyType + " Root notice"},
		"root-turned-off":  {notifyType + " Root notice"},
	}, received)
}

// A NovelAI key whose V5 allowance becomes used up, or whose subscription
// stops being active, earns root one notice for the episode, in root's
// language; other administrators get none, a disabled key none, and the same
// reading recorded again nothing more.
func TestNovelAIAccountNoticesGoToRootOncePerEpisode(t *testing.T) {
	previousDB := model.DB
	previousCache, previousRedis := common.MemoryCacheEnabled, common.RedisEnabled
	previousNotifyLimit := constant.NotifyLimitCount
	previousClient, previousWorker := httpClient, system_setting.WorkerUrl
	previousRunner := novelAINoticeRunner
	fetch := system_setting.GetFetchSetting()
	previousFetch := *fetch
	t.Cleanup(func() {
		model.WaitForChannelReloads()
		model.DB = previousDB
		common.MemoryCacheEnabled, common.RedisEnabled = previousCache, previousRedis
		constant.NotifyLimitCount = previousNotifyLimit
		httpClient, system_setting.WorkerUrl = previousClient, previousWorker
		novelAINoticeRunner = previousRunner
		*fetch = previousFetch
	})
	require.NoError(t, i18n.Init())
	database, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := database.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, database.AutoMigrate(&model.Channel{}, &model.Ability{}, &model.User{}, &model.SystemTask{}, &model.SystemTaskLock{}))
	model.DB = database
	common.MemoryCacheEnabled, common.RedisEnabled = false, false
	constant.NotifyLimitCount = 100
	novelAINoticeRunner = func(send func()) { send() }

	var mutex sync.Mutex
	received := map[string][]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload WebhookPayload
		if err := common.DecodeJson(r.Body, &payload); err == nil {
			mutex.Lock()
			recipient := strings.TrimPrefix(r.URL.Path, "/")
			received[recipient] = append(received[recipient], payload.Type+" "+payload.Title+" | "+payload.Content)
			mutex.Unlock()
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	httpClient, system_setting.WorkerUrl = server.Client(), ""
	fetch.EnableSSRFProtection = false

	on := true
	for _, user := range []struct {
		name     string
		role     int
		language string
	}{
		{"root", common.RoleRootUser, "zhCN"},
		{"admin-with-channel-notices", common.RoleAdminUser, ""},
	} {
		setting, err := common.Marshal(dto.UserSetting{NotifyType: dto.NotifyTypeWebhook, WebhookUrl: server.URL + "/" + user.name, ChannelNotifyEnabled: &on, Language: user.language})
		require.NoError(t, err)
		require.NoError(t, database.Create(&model.User{Username: user.name, Role: user.role, Status: common.UserStatusEnabled, Setting: string(setting), AffCode: user.name}).Error)
	}
	channel := &model.Channel{Name: "nai-pool", Type: constant.ChannelTypeNovelAI, Key: "pst-test-a\npst-test-b\npst-test-off", Status: common.ChannelStatusEnabled,
		ChannelInfo: model.ChannelInfo{IsMultiKey: true, MultiKeySize: 3, MultiKeyStatusList: map[int]int{2: common.ChannelStatusManuallyDisabled}}}
	require.NoError(t, database.Create(channel).Error)

	now := time.Now().Unix()
	usedUp := model.NovelAIKeyReading{ReadAt: now, Source: model.NovelAIReadingByRelay, Tier: model.NovelAIOpusTier, Active: true,
		Usage: &model.NovelAIUsageReading{Percent: 0, PurchasedPercent: 0, Negative: true, SecondsPerPercent: 1800}, RecoverAt: now + 3*3600}
	record := func(updates ...model.NovelAIReadingUpdate) {
		t.Helper()
		_, err := RecordNovelAIReadings(channel.Id, updates)
		require.NoError(t, err)
	}
	record(model.NovelAIReadingUpdate{Index: 0, Key: "pst-test-a", Reading: usedUp})
	record(model.NovelAIReadingUpdate{Index: 0, Key: "pst-test-a", Reading: usedUp})
	record(model.NovelAIReadingUpdate{Index: 2, Key: "pst-test-off", Reading: usedUp})
	lapsed := model.NovelAIKeyReading{ReadAt: now, Source: model.NovelAIReadingByBalance, Tier: model.NovelAIOpusTier, Active: false}
	record(model.NovelAIReadingUpdate{Index: 1, Key: "pst-test-b", Reading: lapsed})

	usedUpType := fmt.Sprintf("novelai_v5_used_up_%d", channel.Id)
	inactiveType := fmt.Sprintf("novelai_subscription_inactive_%d", channel.Id)
	require.Len(t, received["root"], 2, received)
	assert.NotContains(t, received, "admin-with-channel-notices")
	assert.True(t, strings.HasPrefix(received["root"][0], usedUpType+" NovelAI 渠道「nai-pool」"), received["root"][0])
	assert.Contains(t, received["root"][0], "KEY #1 的 V5 非 Anlas 额度已用完")
	assert.Contains(t, received["root"][0], "预计约 3 小时后恢复")
	assert.True(t, strings.HasPrefix(received["root"][1], inactiveType+" NovelAI 渠道「nai-pool」"), received["root"][1])
	assert.Contains(t, received["root"][1], "KEY #2 的 NovelAI 订阅已失效")
	for _, notice := range received["root"] {
		assert.NotContains(t, notice, "pst-test")
	}
}
