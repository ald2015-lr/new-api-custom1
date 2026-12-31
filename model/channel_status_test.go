package model

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

func TestBatchSetChannelTagDatabaseMatrix(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			var driver gorm.Dialector
			switch dialect {
			case "sqlite":
				driver = sqlite.Open(filepath.Join(t.TempDir(), "channel-tags.db"))
			case "mysql":
				dsn := os.Getenv("TEST_MYSQL_DSN")
				if dsn == "" {
					t.Skip("TEST_MYSQL_DSN is not configured")
				}
				driver = mysql.Open(dsn)
			case "postgres":
				dsn := os.Getenv("TEST_POSTGRES_DSN")
				if dsn == "" {
					t.Skip("TEST_POSTGRES_DSN is not configured")
				}
				driver = postgres.Open(dsn)
			}
			db, err := gorm.Open(driver, &gorm.Config{NamingStrategy: schema.NamingStrategy{TablePrefix: "channel_tag_test_"}})
			require.NoError(t, err)
			sqlDB, err := db.DB()
			require.NoError(t, err)
			sqlDB.SetMaxOpenConns(2)
			previousDB, previousType := DB, common.MainDatabaseType()
			DB = db
			common.SetMainDatabaseType(common.DatabaseType(dialect))
			initCol()
			t.Cleanup(func() {
				WaitForChannelReloads()
				DB = previousDB
				common.SetMainDatabaseType(previousType)
				initCol()
				assert.NoError(t, db.Migrator().DropTable(&Ability{}, &Channel{}, &SystemTask{}, &SystemTaskLock{}))
				assert.NoError(t, sqlDB.Close())
			})
			require.NoError(t, db.AutoMigrate(&Channel{}, &Ability{}, &SystemTask{}, &SystemTaskLock{}))
			var version string
			versionQuery := "SELECT version()"
			if dialect == "sqlite" {
				versionQuery = "SELECT sqlite_version()"
			}
			require.NoError(t, db.Raw(versionQuery).Scan(&version).Error)
			t.Logf("database version: %s", version)

			oldTag, newTag := "old-tag", "new-tag"
			priority, weight := int64(7), uint(23)
			channels := []Channel{
				{Name: "enabled", Status: common.ChannelStatusEnabled},
				{Name: "disabled", Status: common.ChannelStatusAutoDisabled},
				{Name: "unselected", Status: common.ChannelStatusEnabled},
			}
			for i := range channels {
				channel := &channels[i]
				channel.Models, channel.Group = "model-a,model-b", "default,second"
				channel.Tag, channel.Priority, channel.Weight = &oldTag, &priority, &weight
				require.NoError(t, db.Create(channel).Error)
				require.NoError(t, channel.AddAbilities(db))
			}
			ids := []int{channels[0].Id, channels[1].Id}
			for _, tc := range []struct {
				name string
				tag  *string
			}{
				{name: "set", tag: &newTag},
				{name: "clear", tag: nil},
			} {
				t.Run(tc.name, func(t *testing.T) {
					saved, err := BatchSetChannelTag(ids, tc.tag)
					require.NoError(t, err)
					assert.Equal(t, ids, saved)
					for i, channel := range channels {
						wantTag := tc.tag
						if i == 2 {
							wantTag = &oldTag
						}
						var stored Channel
						require.NoError(t, db.First(&stored, channel.Id).Error)
						assert.Equal(t, wantTag, stored.Tag, channel.Name)
						assert.Equal(t, channel.Status, stored.Status, channel.Name)
						var abilities []Ability
						require.NoError(t, db.Where("channel_id = ?", channel.Id).Find(&abilities).Error)
						require.Len(t, abilities, 4)
						for _, ability := range abilities {
							assert.Equal(t, wantTag, ability.Tag, channel.Name)
							assert.Equal(t, channel.Status == common.ChannelStatusEnabled, ability.Enabled, channel.Name)
							assert.Equal(t, channel.Priority, ability.Priority, channel.Name)
							assert.Equal(t, weight, ability.Weight, channel.Name)
						}
					}
				})
			}
		})
	}
}

// channelsRevision is the id of the newest channels sync task, 0 without one.
func channelsRevision(t *testing.T) int64 {
	t.Helper()
	revisions, err := GetLatestSyncRevisions()
	require.NoError(t, err)
	return revisions[SyncTopicChannels]
}

func setupChannelStatusTest(t *testing.T) {
	t.Helper()
	truncateTables(t)
	require.NoError(t, DB.Exec("DELETE FROM abilities").Error)
	require.NoError(t, DB.Exec("DELETE FROM channels").Error)

	memoryCacheEnabled := common.MemoryCacheEnabled
	setMemoryCache(false)
	t.Cleanup(func() {
		setMemoryCache(memoryCacheEnabled)
	})
}

func TestUpdateChannelStatusPersistsMultiKeyState(t *testing.T) {
	setupChannelStatusTest(t)

	channel := Channel{
		Name:   "multi-key-status",
		Key:    "key-a\nkey-b",
		Status: common.ChannelStatusEnabled,
		ChannelInfo: ChannelInfo{
			IsMultiKey:           true,
			MultiKeySize:         2,
			MultiKeyMode:         constant.MultiKeyModePolling,
			MultiKeyPollingIndex: 1,
		},
	}
	require.NoError(t, DB.Create(&channel).Error)

	changed := UpdateChannelStatus(channel.Id, "key-a", common.ChannelStatusAutoDisabled, "provider rejected key")
	require.True(t, changed)

	var stored Channel
	require.NoError(t, DB.First(&stored, channel.Id).Error)
	assert.Equal(t, common.ChannelStatusEnabled, stored.Status)
	assert.Equal(t, common.ChannelStatusAutoDisabled, stored.ChannelInfo.MultiKeyStatusList[0])
	assert.Equal(t, "provider rejected key", stored.ChannelInfo.MultiKeyDisabledReason[0])
	assert.NotZero(t, stored.ChannelInfo.MultiKeyDisabledTime[0])
	assert.Equal(t, 1, stored.ChannelInfo.MultiKeyPollingIndex)
}

// Without the memory cache the polling cursor is stored with the key statuses.
// A request that read the channel before a key was disabled or deleted moves
// the cursor only: it neither brings back an older status nor uses such a key.
func TestPollingKeyChoiceKeepsNewerKeyStatuses(t *testing.T) {
	useScheduledChannelDatabase(t)
	setMemoryCache(false)
	channel := Channel{
		Name: "polling-statuses", Key: "key-a\nkey-b\nkey-c", Status: common.ChannelStatusEnabled, Group: "default", Models: "gpt-4o",
		ChannelInfo: ChannelInfo{
			IsMultiKey: true, MultiKeySize: 3, MultiKeyMode: constant.MultiKeyModePolling, MultiKeyPollingIndex: 1,
			MultiKeyStatusList: map[int]int{2: common.ChannelStatusManuallyDisabled},
		},
	}
	require.NoError(t, channel.Insert())
	read := func() *Channel {
		selected, err := CacheGetChannel(channel.Id)
		require.NoError(t, err)
		return selected
	}

	early := read()
	require.True(t, UpdateChannelStatus(channel.Id, "key-b", common.ChannelStatusAutoDisabled, "provider rejected key"))
	key, index, keyErr := early.GetNextEnabledKey()
	require.Nil(t, keyErr)
	assert.Equal(t, "key-a", key)
	assert.Zero(t, index)
	stored := read()
	assert.Equal(t, map[int]int{1: common.ChannelStatusAutoDisabled, 2: common.ChannelStatusManuallyDisabled}, stored.ChannelInfo.MultiKeyStatusList)
	assert.Equal(t, "provider rejected key", stored.ChannelInfo.MultiKeyDisabledReason[1])
	assert.Equal(t, 1, stored.ChannelInfo.MultiKeyPollingIndex)

	// Deleting key-a moves the disabled keys up.
	early = read()
	_, err := UpdateChannelLockedAs(channel.Id, "", func(stored *Channel) error {
		stored.Key = "key-b\nkey-c\nkey-d"
		stored.ChannelInfo.MultiKeyStatusList = map[int]int{0: common.ChannelStatusAutoDisabled, 1: common.ChannelStatusManuallyDisabled}
		return nil
	})
	require.NoError(t, err)
	key, index, keyErr = early.GetNextEnabledKey()
	require.Nil(t, keyErr)
	assert.Equal(t, "key-d", key)
	assert.Equal(t, 2, index)
	stored = read()
	assert.Equal(t, map[int]int{0: common.ChannelStatusAutoDisabled, 1: common.ChannelStatusManuallyDisabled}, stored.ChannelInfo.MultiKeyStatusList)
	assert.Zero(t, stored.ChannelInfo.MultiKeyPollingIndex)
}

// writeAfterNextChannelRead stands for another node: right after the next
// read of the channel, before the writer under test writes, it stores the
// columns write returns for the channel it reads.
func writeAfterNextChannelRead(t *testing.T, channelID int, write func(stored *Channel) map[string]any) {
	t.Helper()
	WaitForChannelReloads() // one would be the next read
	var done atomic.Bool
	require.NoError(t, DB.Callback().Query().After("gorm:query").Register("test:other_node_write", func(tx *gorm.DB) {
		if !strings.HasSuffix(tx.Statement.Table, "channels") || !done.CompareAndSwap(false, true) {
			return
		}
		var stored Channel
		require.NoError(t, DB.First(&stored, "id = ?", channelID).Error)
		require.NoError(t, DB.Model(&Channel{}).Where("id = ?", channelID).Updates(write(&stored)).Error)
	}))
	t.Cleanup(func() { _ = DB.Callback().Query().Remove("test:other_node_write") })
}

// A status change locks the row it reads, and another writer of other_info
// writes back only while no other writer, on any node, changed it since the
// read; otherwise it reads again, so both changes are kept. Both write their
// own columns only, so nothing puts back the key, counters, models or
// channel_info another writer stored.
func TestChannelOtherInfoWritesKeepConcurrentChanges(t *testing.T) {
	useScheduledChannelDatabase(t)
	setMemoryCache(false)

	t.Run("a status change and a balance query of another node", func(t *testing.T) {
		channel := Channel{Name: "status-race", Key: "original-key", Status: common.ChannelStatusEnabled, Models: "original-model", Group: "default", UsedQuota: 100}
		require.NoError(t, channel.Insert())
		concurrentInfo := ChannelInfo{MultiKeyMode: constant.MultiKeyModePolling, MultiKeyPollingIndex: 1}
		// Another node changed what this one does not know of.
		require.NoError(t, DB.Model(&Channel{}).Where("id = ?", channel.Id).Updates(map[string]any{
			"key":          "rotated-key",
			"used_quota":   gorm.Expr("used_quota + ?", 250),
			"models":       "concurrent-model",
			"channel_info": concurrentInfo,
		}).Error)
		// And it stores a balance while the status change holds the row.
		amount := 7.0
		balance := make(chan error, 1)
		var started atomic.Bool
		WaitForChannelReloads()
		require.NoError(t, DB.Callback().Query().After("gorm:query").Register("test:balance_query", func(tx *gorm.DB) {
			if strings.HasSuffix(tx.Statement.Table, "channels") && started.CompareAndSwap(false, true) {
				go func() {
					_, err := UpdateChannelBalanceDetail(channel.Id, func(*ChannelBalanceDetail) (*ChannelBalanceDetail, *float64) {
						return &ChannelBalanceDetail{BalanceResult: jsplugin.BalanceResult{Amount: &amount, Currency: "USD"}}, &amount
					})
					balance <- err
				}()
			}
		}))
		t.Cleanup(func() { _ = DB.Callback().Query().Remove("test:balance_query") })

		require.True(t, UpdateChannelStatus(channel.Id, "", common.ChannelStatusManuallyDisabled, "manual operation"))
		require.NoError(t, <-balance)

		var stored Channel
		require.NoError(t, DB.First(&stored, channel.Id).Error)
		assert.Equal(t, common.ChannelStatusManuallyDisabled, stored.Status)
		assert.Equal(t, "manual operation", stored.GetOtherInfo()["status_reason"])
		detail := stored.GetBalanceDetail()
		require.NotNil(t, detail, stored.OtherInfo)
		require.NotNil(t, detail.Amount)
		assert.Equal(t, 7.0, *detail.Amount)
		assert.Equal(t, "rotated-key", stored.Key)
		assert.Equal(t, int64(350), stored.UsedQuota)
		assert.Equal(t, "concurrent-model", stored.Models)
		assert.Equal(t, concurrentInfo, stored.ChannelInfo)
	})

	t.Run("a balance query and a status change of another node", func(t *testing.T) {
		channel := Channel{Name: "balance-race", Key: "key", Status: common.ChannelStatusEnabled, Models: "balance-model", Group: "default"}
		require.NoError(t, channel.Insert())
		// A channel stored before other_info was written has it NULL.
		require.NoError(t, DB.Model(&Channel{}).Where("id = ?", channel.Id).Update("other_info", gorm.Expr("NULL")).Error)
		writeAfterNextChannelRead(t, channel.Id, func(stored *Channel) map[string]any {
			info := stored.GetOtherInfo()
			info["status_reason"] = "other node"
			stored.SetOtherInfo(info)
			return map[string]any{"other_info": stored.OtherInfo, "status": common.ChannelStatusManuallyDisabled}
		})
		amount := 3.5
		detail, err := UpdateChannelBalanceDetail(channel.Id, func(*ChannelBalanceDetail) (*ChannelBalanceDetail, *float64) {
			return &ChannelBalanceDetail{BalanceResult: jsplugin.BalanceResult{Amount: &amount, Currency: "USD"}}, &amount
		})
		require.NoError(t, err)
		require.NotNil(t, detail)

		var stored Channel
		require.NoError(t, DB.First(&stored, channel.Id).Error)
		assert.Equal(t, common.ChannelStatusManuallyDisabled, stored.Status)
		assert.Equal(t, "other node", stored.GetOtherInfo()["status_reason"])
		assert.Equal(t, 3.5, stored.Balance)
		assert.NotZero(t, stored.BalanceUpdatedTime)
		require.NotNil(t, stored.GetBalanceDetail())
		assert.Equal(t, 3.5, *stored.GetBalanceDetail().Amount)

		// Storing the same failure twice writes the same values again, which
		// MySQL reports as no changed row.
		for range 2 {
			_, err = UpdateChannelBalanceDetail(channel.Id, func(stored *ChannelBalanceDetail) (*ChannelBalanceDetail, *float64) {
				stored.Error = "upstream failed"
				return stored, nil
			})
			require.NoError(t, err)
		}
		require.NoError(t, DB.First(&stored, channel.Id).Error)
		assert.Equal(t, "upstream failed", stored.GetBalanceDetail().Error)
		assert.Equal(t, "other node", stored.GetOtherInfo()["status_reason"])
	})
}

func TestAutoDisableKeepsManualDisable(t *testing.T) {
	for _, cacheEnabled := range []bool{false, true} {
		for _, tc := range []struct {
			name          string
			multiKey      bool
			initialStatus int
			wantChanged   bool
			wantStatus    int
		}{
			{name: "single key manual disable is kept", initialStatus: common.ChannelStatusManuallyDisabled, wantStatus: common.ChannelStatusManuallyDisabled},
			{name: "multi key manual disable is kept", multiKey: true, initialStatus: common.ChannelStatusManuallyDisabled, wantStatus: common.ChannelStatusManuallyDisabled},
			{name: "single key enabled is auto disabled", initialStatus: common.ChannelStatusEnabled, wantChanged: true, wantStatus: common.ChannelStatusAutoDisabled},
			{name: "multi key enabled is auto disabled", multiKey: true, initialStatus: common.ChannelStatusEnabled, wantChanged: true, wantStatus: common.ChannelStatusAutoDisabled},
		} {
			t.Run(fmt.Sprintf("cache=%t/%s", cacheEnabled, tc.name), func(t *testing.T) {
				setupChannelStatusTest(t)
				setMemoryCache(cacheEnabled)

				channel := Channel{Name: t.Name(), Key: "key-a", Status: tc.initialStatus, Models: "test-model", Group: "default"}
				usingKey := "key-a"
				if tc.multiKey {
					// key-b already failed, so a failure on key-a disables every key.
					channel.Key = "key-a\nkey-b"
					channel.ChannelInfo = ChannelInfo{IsMultiKey: true, MultiKeySize: 2, MultiKeyStatusList: map[int]int{1: common.ChannelStatusAutoDisabled}}
				}
				channel.SetOtherInfo(map[string]any{"status_reason": "manual operation", "status_time": int64(1234)})
				require.NoError(t, channel.Insert())
				InitChannelCache()

				changed := UpdateChannelStatus(channel.Id, usingKey, common.ChannelStatusAutoDisabled, "provider rejected key")
				assert.Equal(t, tc.wantChanged, changed)

				stored, err := GetChannelById(channel.Id, true)
				require.NoError(t, err)
				assert.Equal(t, tc.wantStatus, stored.Status)
				if !tc.wantChanged {
					assert.Equal(t, "manual operation", stored.GetOtherInfo()["status_reason"])
					assert.Equal(t, float64(1234), stored.GetOtherInfo()["status_time"])
					assert.Equal(t, channel.ChannelInfo.MultiKeyStatusList, stored.ChannelInfo.MultiKeyStatusList)
				}
				var abilities []Ability
				require.NoError(t, DB.Where("channel_id = ?", channel.Id).Find(&abilities).Error)
				require.NotEmpty(t, abilities)
				for _, ability := range abilities {
					assert.False(t, ability.Enabled)
				}
				if cacheEnabled {
					cached, err := CacheGetChannel(channel.Id)
					require.NoError(t, err)
					assert.Equal(t, tc.wantStatus, cached.Status)
					assert.Equal(t, stored.ChannelInfo.MultiKeyStatusList, cached.ChannelInfo.MultiKeyStatusList)
				}
			})
		}
	}
}

// Changing a channel's type to or from NovelAI clears its balance (Anlas are
// not USD), the balance time and the stored balance detail, and nothing else,
// on every supported database: the rest of other_info stays.
func TestTypeChangeForgetsTheBalanceDatabaseMatrix(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			var driver gorm.Dialector
			switch dialect {
			case "sqlite":
				driver = sqlite.Open(":memory:")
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
			db, err := gorm.Open(driver, &gorm.Config{NamingStrategy: schema.NamingStrategy{TablePrefix: "clear_balance_test_"}})
			require.NoError(t, err)
			sqlDB, err := db.DB()
			require.NoError(t, err)
			sqlDB.SetMaxOpenConns(1)
			previousDB, previousType := DB, common.MainDatabaseType()
			DB = db
			common.SetMainDatabaseType(common.DatabaseType(dialect))
			t.Cleanup(func() {
				WaitForChannelReloads()
				require.NoError(t, db.Migrator().DropTable(&Channel{}, &Ability{}, &SystemTask{}, &SystemTaskLock{}))
				DB = previousDB
				common.SetMainDatabaseType(previousType)
				require.NoError(t, sqlDB.Close())
			})
			require.NoError(t, db.AutoMigrate(&Channel{}, &Ability{}, &SystemTask{}, &SystemTaskLock{}))
			var version string
			query := "SELECT version()"
			if dialect == "sqlite" {
				query = "SELECT sqlite_version()"
			}
			require.NoError(t, db.Raw(query).Scan(&version).Error)
			t.Logf("database version: %s", version)
			channel := &Channel{Name: "novelai", Key: "pst-kept", Type: constant.ChannelTypeNovelAI, Status: common.ChannelStatusEnabled,
				Balance: 10250, BalanceUpdatedTime: 1700000000, UsedQuota: 42,
				OtherInfo: `{"status_reason":"kept","balance_detail":{"amount":10250,"currency":"Anlas","unlimited":false,"windows":[]},"novelai_account":{"keys":{"0":{"read_at":1700000000,"tier":3,"active":true}}}}`}
			require.NoError(t, db.Create(channel).Error)

			channel = &Channel{Id: channel.Id, Type: constant.ChannelTypeOpenAI}
			_, err = SaveChannelEdit(channel, "", func(_, edited *Channel) error {
				edited.ForgetBalance()
				return nil
			})
			require.NoError(t, err)

			assert.Zero(t, channel.Balance)
			assert.Zero(t, channel.BalanceUpdatedTime)
			assert.Nil(t, channel.GetBalanceDetail())
			var stored Channel
			require.NoError(t, db.First(&stored, channel.Id).Error)
			assert.Zero(t, stored.Balance)
			assert.Zero(t, stored.BalanceUpdatedTime)
			assert.Nil(t, stored.GetBalanceDetail())
			assert.Equal(t, map[string]any{"status_reason": "kept"}, stored.GetOtherInfo())
			assert.Equal(t, "pst-kept", stored.Key)
			assert.Equal(t, "novelai", stored.Name)
			assert.Equal(t, constant.ChannelTypeOpenAI, stored.Type)
			assert.Equal(t, int64(42), stored.UsedQuota)
		})
	}
}

// A status set by hand reaches every node at once through the channels topic.
// An automatic change, made for the key a request or a channel test used, is
// left to the periodic channel sync and bumps nothing.
func TestUpdateChannelStatusBumpsChannelsOnlyForChangesByHand(t *testing.T) {
	for _, cacheEnabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("cache=%t", cacheEnabled), func(t *testing.T) {
			setupChannelStatusTest(t)
			setMemoryCache(cacheEnabled)
			revision := func() int64 { return channelsRevision(t) }
			single := Channel{Name: "status-single", Key: "key-a", Status: common.ChannelStatusEnabled, Models: "status-model", Group: "default"}
			multi := Channel{Name: "status-multi", Key: "key-a\nkey-b", Status: common.ChannelStatusEnabled, Models: "status-model", Group: "default",
				ChannelInfo: ChannelInfo{IsMultiKey: true, MultiKeySize: 2, MultiKeyMode: constant.MultiKeyModePolling}}
			require.NoError(t, single.Insert())
			require.NoError(t, multi.Insert())
			InitChannelCache()

			for _, step := range []struct {
				name     string
				id       int
				usingKey string
				status   int
				bump     bool
			}{
				{name: "a request disables a key", id: multi.Id, usingKey: "key-a", status: common.ChannelStatusAutoDisabled},
				{name: "a request disables a single-key channel", id: single.Id, usingKey: "key-a", status: common.ChannelStatusAutoDisabled},
				{name: "a test re-enables the channel", id: single.Id, usingKey: "key-a", status: common.ChannelStatusEnabled},
				{name: "an admin disables a channel", id: single.Id, status: common.ChannelStatusManuallyDisabled, bump: true},
				{name: "an admin disables it again", id: single.Id, status: common.ChannelStatusManuallyDisabled},
				{name: "an admin enables a channel", id: single.Id, status: common.ChannelStatusEnabled, bump: true},
				{name: "an admin disables a multi-key channel", id: multi.Id, status: common.ChannelStatusManuallyDisabled, bump: true},
			} {
				before := revision()
				changed := UpdateChannelStatus(step.id, step.usingKey, step.status, step.name)
				assert.Equal(t, step.bump || step.usingKey != "", changed, step.name)
				assert.Equal(t, step.bump, before != revision(), step.name)
			}
		})
	}
}

// The master runs a plugin's scheduled hook when a key is disabled
// automatically, so a follower's automatic disable of such a key bumps the
// channels topic; the master's own, or one for a plugin without the hook,
// does not.
func TestAutoDisableOfAScheduledPluginKeyBumpsChannelsOnFollowers(t *testing.T) {
	setupChannelStatusTest(t)
	master := common.IsMasterNode
	t.Cleanup(func() { common.IsMasterNode = master })
	for key, hooks := range map[string]string{
		"status-scheduled": `export function scheduled() { return {next: 3600}; }`,
		"status-plain":     "",
	} {
		_, err := jsplugin.DefaultRegistry.Register(`export const meta = {apiVersion: 1, key: "`+key+`", name: "Status", version: "1.0.0", author: {name: "Test"}, relay: [{incoming_path: "/v1/chat/completions", upstream_path: "/chat"}]};`+hooks, jsplugin.Options{})
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, jsplugin.DefaultRegistry.Unregister(key)) })
	}
	revision := func() int64 { return channelsRevision(t) }

	for _, tc := range []struct {
		plugin string
		master bool
		bump   bool
	}{
		{plugin: "status-scheduled", bump: true},
		{plugin: "status-scheduled", master: true},
		{plugin: "status-plain"},
	} {
		t.Run(fmt.Sprintf("%s/master=%t", tc.plugin, tc.master), func(t *testing.T) {
			common.IsMasterNode = tc.master
			channel := Channel{Type: constant.ChannelTypeTaskPlugin, Name: t.Name(), Key: "key-a", Status: common.ChannelStatusEnabled, Models: "status-model", Group: "default"}
			channel.SetSetting(dto.ChannelSettings{TaskPluginKey: tc.plugin})
			require.NoError(t, channel.Insert())

			before := revision()
			require.True(t, UpdateChannelStatus(channel.Id, "key-a", common.ChannelStatusAutoDisabled, "quota"))
			assert.Equal(t, tc.bump, before != revision())
		})
	}
}

// The last reading of each key's NovelAI account lives in the channel's
// other_info, written through UpdateChannelOtherInfo on every database: a
// newer reading replaces an older one, a failure only notes the error,
// readings and failures keep the order they were taken in, a 402 marks the
// stored reading used up, readings follow their keys when keys
// change, the balance is the Anlas of the enabled keys, and a key crossing
// into used up (or out of an active subscription) is due one notice an
// episode.
func TestNovelAIAccountReadingsDatabaseMatrix(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			var driver gorm.Dialector
			switch dialect {
			case "sqlite":
				driver = sqlite.Open(filepath.Join(t.TempDir(), "novelai-account.db"))
			case "mysql":
				dsn := os.Getenv("TEST_MYSQL_DSN")
				if dsn == "" {
					t.Skip("TEST_MYSQL_DSN is not configured")
				}
				driver = mysql.Open(dsn)
			case "postgres":
				dsn := os.Getenv("TEST_POSTGRES_DSN")
				if dsn == "" {
					t.Skip("TEST_POSTGRES_DSN is not configured")
				}
				driver = postgres.Open(dsn)
			}
			db, err := gorm.Open(driver, &gorm.Config{NamingStrategy: schema.NamingStrategy{TablePrefix: "novelai_account_test_"}})
			require.NoError(t, err)
			sqlDB, err := db.DB()
			require.NoError(t, err)
			sqlDB.SetMaxOpenConns(2)
			previousDB, previousType, previousCache := DB, common.MainDatabaseType(), common.MemoryCacheEnabled
			DB = db
			common.SetMainDatabaseType(common.DatabaseType(dialect))
			setMemoryCache(false)
			initCol()
			t.Cleanup(func() {
				WaitForChannelReloads()
				DB = previousDB
				common.SetMainDatabaseType(previousType)
				setMemoryCache(previousCache)
				initCol()
				assert.NoError(t, db.Migrator().DropTable(&Channel{}, &Ability{}, &SystemTask{}, &SystemTaskLock{}))
				assert.NoError(t, sqlDB.Close())
			})
			require.NoError(t, db.AutoMigrate(&Channel{}, &Ability{}, &SystemTask{}, &SystemTaskLock{}))
			var version string
			versionQuery := "SELECT version()"
			if dialect == "sqlite" {
				versionQuery = "SELECT sqlite_version()"
			}
			require.NoError(t, db.Raw(versionQuery).Scan(&version).Error)
			t.Logf("database version: %s", version)

			now := time.Unix(1797900000, 0)
			anlas := func(value int64) *int64 { return &value }
			reading := func(readAt int64, percent, purchased float64, negative bool, balance int64) NovelAIKeyReading {
				return NovelAIKeyReading{ReadAt: readAt, Source: "balance", Tier: NovelAIOpusTier, Active: true, Anlas: anlas(balance),
					Usage: &NovelAIUsageReading{Percent: percent, PurchasedPercent: purchased, Negative: negative, SecondsPerPercent: 7888}}
			}
			stored := func(t *testing.T, id int) (Channel, ChannelNovelAIAccount) {
				t.Helper()
				var channel Channel
				require.NoError(t, db.First(&channel, id).Error)
				return channel, channel.GetNovelAIAccount()
			}
			newChannel := func(t *testing.T, keys string, multi bool, statuses map[int]int) *Channel {
				t.Helper()
				channel := &Channel{Name: t.Name(), Type: constant.ChannelTypeNovelAI, Key: keys, Status: common.ChannelStatusEnabled,
					OtherInfo: `{"status_reason":"kept"}`}
				if multi {
					channel.ChannelInfo = ChannelInfo{IsMultiKey: true, MultiKeySize: len(strings.Split(keys, "\n")), MultiKeyStatusList: statuses}
				}
				require.NoError(t, db.Create(channel).Error)
				return channel
			}

			t.Run("readings, failures, refusals and the balance", func(t *testing.T) {
				channel := newChannel(t, "pst-test-a\npst-test-b\npst-test-c", true, map[int]int{2: common.ChannelStatusManuallyDisabled})
				write, err := UpdateChannelNovelAIAccount(channel.Id, []NovelAIReadingUpdate{
					{Index: 0, Key: "pst-test-a", Reading: reading(now.Unix()-60, 0, 101, false, 19641)},
					{Index: 1, Key: "pst-test-b", Reading: reading(now.Unix()-60, 40, 0, false, 100)},
					{Index: 2, Key: "pst-test-c", Reading: reading(now.Unix()-60, 50, 0, false, 5000)},
					// A key changed while it was read: dropped.
					{Index: 1, Key: "pst-test-replaced", Reading: reading(now.Unix(), 0, 0, true, 1)},
				}, now)
				require.NoError(t, err)
				assert.True(t, write.Written)
				got, account := stored(t, channel.Id)
				assert.Equal(t, "kept", got.GetOtherInfo()["status_reason"])
				require.Len(t, account.Keys, 3)
				assert.Equal(t, 40.0, account.Keys["1"].Usage.Percent)
				// The balance is the Anlas of the enabled keys; key #3 is disabled.
				assert.Equal(t, 19741.0, got.Balance)
				assert.Equal(t, now.Unix(), got.BalanceUpdatedTime)
				detail := got.GetBalanceDetail()
				require.NotNil(t, detail)
				require.NotNil(t, detail.Amount)
				assert.Equal(t, 19741.0, *detail.Amount)
				assert.Equal(t, "Anlas", detail.Currency)
				assert.Empty(t, detail.Keys)
				assert.Equal(t, NovelAIV5Available, write.Summary.State)

				// An older reading loses; a failure keeps the reading and notes why.
				_, err = UpdateChannelNovelAIAccount(channel.Id, []NovelAIReadingUpdate{
					{Index: 0, Key: "pst-test-a", Reading: reading(now.Unix()-120, 0, 0, true, 0)},
					{Index: 1, Key: "pst-test-b", Reading: NovelAIKeyReading{Error: "NovelAI account answered HTTP 429", ErrorAt: now.Unix(),
						ErrorKey: "NovelAI account answered HTTP {{status}}", ErrorParams: map[string]any{"status": 429}}},
				}, now)
				require.NoError(t, err)
				_, account = stored(t, channel.Id)
				assert.Equal(t, 101.0, account.Keys["0"].Usage.PurchasedPercent)
				assert.Equal(t, 40.0, account.Keys["1"].Usage.Percent)
				assert.Equal(t, "NovelAI account answered HTTP 429", account.Keys["1"].Error)
				assert.Equal(t, "NovelAI account answered HTTP {{status}}", account.Keys["1"].ErrorKey, "the console translates the failure")
				assert.Equal(t, map[string]any{"status": 429.0}, account.Keys["1"].ErrorParams)

				// A 402 for a V5 image the reading shows free marks it used up.
				write, err = UpdateChannelNovelAIAccount(channel.Id, []NovelAIReadingUpdate{{Index: 1, Key: "pst-test-b", Refused: true}}, now)
				require.NoError(t, err)
				_, account = stored(t, channel.Id)
				marked := account.Keys["1"]
				assert.True(t, marked.Usage.Negative)
				assert.Equal(t, 40.0, marked.Usage.Percent)
				assert.Equal(t, now.Unix(), marked.RefusedAt)
				assert.Equal(t, "refusal", marked.Source)
				assert.Zero(t, marked.RecoverAt)
				assert.Equal(t, NovelAIV5UsedUp, NovelAIV5State(&marked))
				assert.Equal(t, []int{1}, write.CrossedUsedUp)
				// A copy of the same fetch does not lift the mark; a newer reading does.
				_, err = UpdateChannelNovelAIAccount(channel.Id, []NovelAIReadingUpdate{{Index: 1, Key: "pst-test-b", Reading: reading(now.Unix()-60, 40, 0, false, 100)}}, now)
				require.NoError(t, err)
				_, account = stored(t, channel.Id)
				assert.True(t, account.Keys["1"].Usage.Negative)
				_, err = UpdateChannelNovelAIAccount(channel.Id, []NovelAIReadingUpdate{{Index: 1, Key: "pst-test-b", Reading: reading(now.Unix(), 39, 0, false, 90)}}, now)
				require.NoError(t, err)
				_, account = stored(t, channel.Id)
				assert.False(t, account.Keys["1"].Usage.Negative)
				assert.Zero(t, account.Keys["1"].RefusedAt)
				assert.Empty(t, account.Keys["1"].Error)
				assert.Empty(t, account.Keys["1"].ErrorKey)
				assert.Nil(t, account.Keys["1"].ErrorParams)

				// A refusal without a stored reading has nothing to mark.
				other := newChannel(t, "pst-test-solo", false, nil)
				write, err = UpdateChannelNovelAIAccount(other.Id, []NovelAIReadingUpdate{{Index: 0, Key: "pst-test-solo", Refused: true}}, now)
				require.NoError(t, err)
				assert.False(t, write.Written)
				_, account = stored(t, other.Id)
				assert.Empty(t, account.Keys)

				// Another channel type keeps no reading.
				openai := &Channel{Name: "openai", Type: constant.ChannelTypeOpenAI, Key: "sk-test", Status: common.ChannelStatusEnabled}
				require.NoError(t, db.Create(openai).Error)
				write, err = UpdateChannelNovelAIAccount(openai.Id, []NovelAIReadingUpdate{{Index: 0, Key: "sk-test", Reading: reading(now.Unix(), 50, 0, false, 1)}}, now)
				require.NoError(t, err)
				assert.False(t, write.Written)
			})

			t.Run("readings and failures keep the order they were taken in", func(t *testing.T) {
				channel := newChannel(t, "pst-test-a\npst-test-b", true, nil)
				revoked := NovelAIKeyReading{Error: "NovelAI account answered HTTP 401: Invalid accessToken.", ErrorAt: now.Unix(),
					ErrorKey: "NovelAI account answered HTTP {{status}}: {{message}}", ErrorParams: map[string]any{"status": 401, "message": "Invalid accessToken."}}
				timeout := func(at int64) NovelAIKeyReading {
					return NovelAIKeyReading{Error: "NovelAI account request failed: timeout", ErrorAt: at}
				}
				_, err := UpdateChannelNovelAIAccount(channel.Id, []NovelAIReadingUpdate{
					{Index: 0, Key: "pst-test-a", Reading: reading(now.Unix()-600, 80, 0, false, 100)},
					// Written at once, by a relay state change or a channel test.
					{Index: 1, Key: "pst-test-b", Reading: reading(now.Unix()+30, 80, 0, false, 200)},
				}, now.Add(30*time.Second))
				require.NoError(t, err)

				// Key #1 is revoked: a balance update fails with 401. A reading
				// the relay fetched before that waited in its buffer and comes
				// later: it is newer than the stored reading, so it shows, but
				// the failure after it still stands.
				_, err = UpdateChannelNovelAIAccount(channel.Id, []NovelAIReadingUpdate{{Index: 0, Key: "pst-test-a", Reading: revoked}}, now)
				require.NoError(t, err)
				write, err := UpdateChannelNovelAIAccount(channel.Id, []NovelAIReadingUpdate{
					{Index: 0, Key: "pst-test-a", Reading: reading(now.Unix()-60, 70, 0, false, 90)},
				}, now.Add(time.Minute))
				require.NoError(t, err)
				got, account := stored(t, channel.Id)
				key := account.Keys["0"]
				assert.Equal(t, now.Unix()-60, key.ReadAt)
				assert.Equal(t, 70.0, key.Usage.Percent)
				assert.Equal(t, revoked.Error, key.Error, "an older reading does not clear a newer failure")
				assert.Equal(t, now.Unix(), key.ErrorAt)
				assert.Equal(t, revoked.ErrorKey, key.ErrorKey)
				assert.Equal(t, map[string]any{"status": 401.0, "message": "Invalid accessToken."}, key.ErrorParams)
				assert.Equal(t, 1, write.Summary.KeysReadFailed)
				assert.Equal(t, NovelAIV5Available, NovelAIV5State(&key), "the reading still shows")
				assert.Equal(t, 290.0, got.Balance, "the reading's Anlas count")
				require.NotNil(t, got.GetBalanceDetail())
				assert.Equal(t, revoked.Error, got.GetBalanceDetail().Error, "the balance keeps the failure the reading came before")

				// A balance update that timed out on key #2 before its stored
				// reading writes after it: the failure is older and is dropped.
				write, err = UpdateChannelNovelAIAccount(channel.Id, []NovelAIReadingUpdate{
					{Index: 1, Key: "pst-test-b", Reading: timeout(now.Unix() + 10)},
				}, now.Add(20*time.Second))
				require.NoError(t, err)
				_, account = stored(t, channel.Id)
				assert.Empty(t, account.Keys["1"].Error, "an older failure does not mark a newer reading failed")
				assert.Zero(t, account.Keys["1"].ErrorAt)
				assert.Equal(t, 80.0, account.Keys["1"].Usage.Percent)
				assert.Equal(t, 1, write.Summary.KeysReadFailed, "only key #1")

				// Within the same second the one written last wins.
				write, err = UpdateChannelNovelAIAccount(channel.Id, []NovelAIReadingUpdate{
					{Index: 1, Key: "pst-test-b", Reading: timeout(now.Unix() + 30)},
				}, now.Add(30*time.Second))
				require.NoError(t, err)
				_, account = stored(t, channel.Id)
				assert.Equal(t, "NovelAI account request failed: timeout", account.Keys["1"].Error)
				assert.Equal(t, 2, write.Summary.KeysReadFailed)
				write, err = UpdateChannelNovelAIAccount(channel.Id, []NovelAIReadingUpdate{
					{Index: 0, Key: "pst-test-a", Reading: reading(now.Unix(), 60, 0, false, 80)},
				}, now.Add(time.Minute))
				require.NoError(t, err)
				got, account = stored(t, channel.Id)
				assert.Empty(t, account.Keys["0"].Error, "a reading as new as the failure clears it")
				assert.Zero(t, account.Keys["0"].ErrorAt)
				assert.Empty(t, account.Keys["0"].ErrorKey)
				assert.Nil(t, account.Keys["0"].ErrorParams)
				assert.Equal(t, 1, write.Summary.KeysReadFailed, "only key #2")
				assert.Empty(t, got.GetBalanceDetail().Error)
			})

			t.Run("readings follow their keys", func(t *testing.T) {
				channel := newChannel(t, "pst-test-a\npst-test-b\npst-test-c", true, nil)
				_, err := UpdateChannelNovelAIAccount(channel.Id, []NovelAIReadingUpdate{
					{Index: 0, Key: "pst-test-a", Reading: reading(now.Unix(), 50, 0, false, 100)},
					{Index: 1, Key: "pst-test-b", Reading: reading(now.Unix()-600, 1, 0, false, 20)},
					{Index: 2, Key: "pst-test-c", Reading: reading(now.Unix()-300, 6, 0, false, 30)},
				}, now)
				require.NoError(t, err)
				// Deleting the first key moves the readings of the others down;
				// the deleted key's reading, the newest, does not stay behind.
				_, err = UpdateChannelLocked(channel.Id, func(stored *Channel) error {
					before := stored.Key
					stored.Key = "pst-test-b\npst-test-c"
					stored.ChannelInfo.MultiKeySize = 2
					RemapNovelAIAccountKeys(stored, before)
					return nil
				})
				require.NoError(t, err)
				_, err = UpdateChannelNovelAIAccount(channel.Id, nil, now)
				require.NoError(t, err)
				got, account := stored(t, channel.Id)
				require.Len(t, account.Keys, 2)
				assert.Equal(t, 1.0, account.Keys["0"].Usage.Percent)
				assert.Equal(t, 6.0, account.Keys["1"].Usage.Percent)
				assert.Equal(t, 50.0, got.Balance, "the balance follows the keys left")
				assert.Equal(t, "kept", got.GetOtherInfo()["status_reason"])

				// Readings past the keys are pruned on the next write.
				require.NoError(t, db.Model(&Channel{}).Where("id = ?", channel.Id).Updates(map[string]any{
					"key": "pst-test-b", "channel_info": ChannelInfo{IsMultiKey: true, MultiKeySize: 1}}).Error)
				_, err = UpdateChannelNovelAIAccount(channel.Id, nil, now)
				require.NoError(t, err)
				_, account = stored(t, channel.Id)
				assert.Equal(t, []string{"0"}, sortedKeys(account.Keys))

				// A single-key channel whose key is replaced forgets the reading.
				single := newChannel(t, "pst-test-old", false, nil)
				_, err = UpdateChannelNovelAIAccount(single.Id, []NovelAIReadingUpdate{{Index: 0, Key: "pst-test-old", Reading: reading(now.Unix(), 50, 0, false, 100)}}, now)
				require.NoError(t, err)
				_, err = UpdateChannelLocked(single.Id, func(stored *Channel) error {
					before := stored.Key
					stored.Key = "pst-test-new"
					RemapNovelAIAccountKeys(stored, before)
					return nil
				})
				require.NoError(t, err)
				_, account = stored(t, single.Id)
				assert.Empty(t, account.Keys)
			})

			t.Run("one notice an episode", func(t *testing.T) {
				channel := newChannel(t, "pst-test-a\npst-test-off", true, map[int]int{1: common.ChannelStatusManuallyDisabled})
				record := func(at time.Time, update NovelAIReadingUpdate) NovelAIAccountWrite {
					t.Helper()
					write, err := UpdateChannelNovelAIAccount(channel.Id, []NovelAIReadingUpdate{update}, at)
					require.NoError(t, err)
					return write
				}
				keyA := func(at time.Time, percent float64, negative bool) NovelAIReadingUpdate {
					return NovelAIReadingUpdate{Index: 0, Key: "pst-test-a", Reading: reading(at.Unix(), percent, 0, negative, 10)}
				}
				t0 := now
				assert.Equal(t, []int{0}, record(t0, keyA(t0, 0, true)).CrossedUsedUp)
				assert.Empty(t, record(t0.Add(time.Minute), keyA(t0.Add(time.Minute), 5, false)).CrossedUsedUp, "low keeps the episode")
				assert.Empty(t, record(t0.Add(2*time.Minute), keyA(t0.Add(2*time.Minute), 1, false)).CrossedUsedUp, "used up again in the same episode")
				// Back to available ends the episode, but a notice waits 6 hours.
				record(t0.Add(time.Hour), keyA(t0.Add(time.Hour), 50, false))
				assert.Empty(t, record(t0.Add(2*time.Hour), keyA(t0.Add(2*time.Hour), 0, false)).CrossedUsedUp)
				record(t0.Add(3*time.Hour), keyA(t0.Add(3*time.Hour), 80, false))
				assert.Equal(t, []int{0}, record(t0.Add(7*time.Hour), keyA(t0.Add(7*time.Hour), 1, false)).CrossedUsedUp)
				// A disabled key is due no notice.
				assert.Empty(t, record(t0, NovelAIReadingUpdate{Index: 1, Key: "pst-test-off", Reading: reading(t0.Unix(), 0, 0, true, 0)}).CrossedUsedUp)

				// A subscription that stops being active, whatever its tier.
				lapsed := reading(t0.Add(8*time.Hour).Unix(), 0, 0, false, 10)
				lapsed.Active, lapsed.Tier = false, 0
				write := record(t0.Add(8*time.Hour), NovelAIReadingUpdate{Index: 0, Key: "pst-test-a", Reading: lapsed})
				assert.Equal(t, []int{0}, write.CrossedInactive)
				assert.Empty(t, write.CrossedUsedUp)
				lapsed.ReadAt = t0.Add(9 * time.Hour).Unix()
				assert.Empty(t, record(t0.Add(9*time.Hour), NovelAIReadingUpdate{Index: 0, Key: "pst-test-a", Reading: lapsed}).CrossedInactive)
				record(t0.Add(10*time.Hour), keyA(t0.Add(10*time.Hour), 80, false))
				lapsed.ReadAt = t0.Add(17 * time.Hour).Unix()
				assert.Equal(t, []int{0}, record(t0.Add(17*time.Hour), NovelAIReadingUpdate{Index: 0, Key: "pst-test-a", Reading: lapsed}).CrossedInactive)
			})

			t.Run("an edit keeps the stored readings", func(t *testing.T) {
				submitted := `{"status_reason":"edited","novelai_account":{"keys":{"0":{"read_at":1,"tier":3,"active":true}}}}`
				storedInfo := `{"novelai_account":{"keys":{"0":{"read_at":5,"tier":3,"active":true}}},"status_reason":"old"}`
				var kept map[string]any
				require.NoError(t, common.UnmarshalJsonStr(KeepNovelAIAccount(submitted, storedInfo), &kept))
				assert.Equal(t, "edited", kept["status_reason"])
				assert.Equal(t, float64(5), kept["novelai_account"].(map[string]any)["keys"].(map[string]any)["0"].(map[string]any)["read_at"])
				kept = map[string]any{}
				require.NoError(t, common.UnmarshalJsonStr(KeepNovelAIAccount(submitted, `{"status_reason":"old"}`), &kept))
				assert.NotContains(t, kept, "novelai_account")

				// An other_info of null is an empty one: the readings stay, and
				// none is "null" again.
				kept = map[string]any{}
				require.NoError(t, common.UnmarshalJsonStr(KeepNovelAIAccount("null", storedInfo), &kept))
				assert.Contains(t, kept, "novelai_account")
				assert.Equal(t, "{}", KeepNovelAIAccount("null", `{"status_reason":"old"}`))
			})

			t.Run("a stored other_info of null takes readings", func(t *testing.T) {
				channel := newChannel(t, "pst-test-null", false, nil)
				require.NoError(t, db.Model(&Channel{}).Where("id = ?", channel.Id).Update("other_info", "null").Error)
				write, err := UpdateChannelNovelAIAccount(channel.Id, []NovelAIReadingUpdate{
					{Index: 0, Key: "pst-test-null", Reading: reading(now.Unix(), 40, 0, false, 100)},
				}, now)
				require.NoError(t, err)
				assert.True(t, write.Written)
				got, account := stored(t, channel.Id)
				assert.Equal(t, 40.0, account.Keys["0"].Usage.Percent)
				assert.Equal(t, 100.0, got.Balance)
			})
		})
	}
}

// A NovelAI channel's summary counts its enabled keys by state, so the list
// can tell the Opus keys with V5 allowance from keys below Opus and keys
// read without usage.
func TestNovelAIAccountSummaryCountsKeysByState(t *testing.T) {
	now := time.Unix(1797900000, 0)
	opus := func(percent float64) NovelAIKeyReading {
		return NovelAIKeyReading{ReadAt: now.Unix() - 60, Tier: NovelAIOpusTier, Active: true,
			Usage: &NovelAIUsageReading{Percent: percent}}
	}
	scroll := NovelAIKeyReading{ReadAt: now.Unix() - 60, Tier: 2, Active: true}
	unknown := opus(0)
	unknown.Usage = nil
	// Key 5 was never read: NovelAI refused its read. Key 6 keeps its last
	// reading although its latest read failed. Key 7 was never tried.
	refused := NovelAIKeyReading{Error: "NovelAI account answered HTTP 401: Invalid accessToken.", ErrorAt: now.Unix() - 30}
	failedAgain := opus(80)
	failedAgain.Error, failedAgain.ErrorAt = "NovelAI account request failed: timeout", now.Unix()-30
	account := ChannelNovelAIAccount{Keys: map[string]NovelAIKeyReading{
		"0": opus(50), "1": scroll, "2": unknown, "3": opus(80), "4": scroll, "5": refused, "6": failedAgain,
	}}
	encoded, err := common.Marshal(map[string]any{channelNovelAIAccountKey: account})
	require.NoError(t, err)
	channel := &Channel{Type: constant.ChannelTypeNovelAI, OtherInfo: string(encoded), ChannelInfo: ChannelInfo{
		IsMultiKey: true, MultiKeySize: 8, MultiKeyStatusList: map[int]int{4: common.ChannelStatusManuallyDisabled}}}

	detail := NovelAIAccountDetailOf(channel, now)
	summary := detail.NovelAIAccountSummary

	assert.Equal(t, 7, summary.KeysEnabled)
	assert.Equal(t, 3, summary.KeysAvailable)
	assert.Equal(t, 1, summary.KeysNone, "the disabled Scroll key does not count")
	assert.Equal(t, 1, summary.KeysUnknown)
	assert.Equal(t, 2, summary.KeysReadFailed, "a key never read and a key whose latest read failed")
	assert.Equal(t, 1, summary.KeysUnread, "a refused key is not unread")
	assert.Equal(t, NovelAIV5ReadFailed, summary.State, "a key that cannot be read outranks an unknown allowance")
	assert.Equal(t, NovelAIV5ReadFailed, detail.Keys[5].State)
	assert.Equal(t, NovelAIV5Available, detail.Keys[6].State, "the last reading still shows")
	assert.Equal(t, NovelAIV5Unread, detail.Keys[7].State)
}

// A stale reading counts as one needing attention only for a key the banner
// counts (used up, low or inactive), and the channel's stale read time is
// the oldest of those keys, not of every key.
func TestNovelAIAccountSummaryStaleAttention(t *testing.T) {
	now := time.Unix(1797900000, 0)
	read := func(ago time.Duration, percent float64, usage bool) NovelAIKeyReading {
		reading := NovelAIKeyReading{ReadAt: now.Add(-ago).Unix(), Tier: NovelAIOpusTier, Active: true}
		if usage {
			reading.Usage = &NovelAIUsageReading{Percent: percent}
		}
		return reading
	}
	account := ChannelNovelAIAccount{Keys: map[string]NovelAIKeyReading{
		"0": read(96*time.Hour, 80, true), // available and idle: never stale
		"1": read(7*time.Hour, 0, true),   // used up
		"2": read(9*time.Hour, 0, false),  // unknown
	}}
	encoded, err := common.Marshal(map[string]any{channelNovelAIAccountKey: account})
	require.NoError(t, err)
	channel := &Channel{Type: constant.ChannelTypeNovelAI, OtherInfo: string(encoded), ChannelInfo: ChannelInfo{IsMultiKey: true, MultiKeySize: 3}}

	detail := NovelAIAccountDetailOf(channel, now)

	assert.Equal(t, 1, detail.KeysStaleAttention)
	assert.Equal(t, now.Add(-7*time.Hour).Unix(), detail.StaleReadAt)
	assert.Equal(t, now.Add(-96*time.Hour).Unix(), detail.OldestReadAt)
	assert.True(t, detail.Keys[2].Stale, "the details still flag the unknown key's old reading")
}

func sortedKeys[V any](values map[string]V) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

// A test that succeeds enables a channel that failing requests disabled, in the
// database and in memory, but not one that an administrator disabled on another
// node while the test ran. The recovery locks the row it reads, so nothing
// changes the status after that.
func TestRecoverAutoDisabledChannelKeepsConcurrentManualDisable(t *testing.T) {
	setupChannelStatusTest(t)
	setMemoryCache(true)
	single := Channel{Name: "recovery", Key: "fixture-key", Status: common.ChannelStatusAutoDisabled, Models: "test-model", Group: "default"}
	multi := Channel{Name: "recovery-keys", Key: "key-a\nkey-b", Status: common.ChannelStatusAutoDisabled, Models: "test-model", Group: "default",
		ChannelInfo: ChannelInfo{IsMultiKey: true, MultiKeySize: 2, MultiKeyStatusList: map[int]int{0: common.ChannelStatusManuallyDisabled, 1: common.ChannelStatusAutoDisabled}}}
	for _, tc := range []struct {
		name, usingKey string
		channel        Channel
		disabledByHand bool
		wantStatus     int
	}{
		{"disabled by hand meanwhile", "fixture-key", single, true, common.ChannelStatusManuallyDisabled},
		{"single key", "fixture-key", single, false, common.ChannelStatusEnabled},
		{"multi-key", "key-b", multi, false, common.ChannelStatusEnabled},
		{"key gone", "key-c", multi, false, common.ChannelStatusAutoDisabled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			channel := tc.channel
			require.NoError(t, channel.Insert())
			require.NoError(t, ReloadChannelCache())
			if tc.disabledByHand {
				require.NoError(t, DB.Model(&Channel{}).Where("id = ?", channel.Id).Update("status", common.ChannelStatusManuallyDisabled).Error)
			}
			enabled := tc.wantStatus == common.ChannelStatusEnabled
			assert.Equal(t, enabled, RecoverAutoDisabledChannel(channel.Id, tc.usingKey))
			stored, err := GetChannelById(channel.Id, true)
			require.NoError(t, err)
			cached, err := CacheGetChannel(channel.Id)
			require.NoError(t, err)
			for _, got := range []*Channel{stored, cached} {
				assert.Equal(t, tc.wantStatus, got.Status)
				if tc.channel.ChannelInfo.IsMultiKey && enabled {
					assert.Equal(t, map[int]int{0: common.ChannelStatusManuallyDisabled}, got.ChannelInfo.MultiKeyStatusList)
				}
			}
			var ability Ability
			require.NoError(t, DB.First(&ability, "channel_id = ?", channel.Id).Error)
			assert.Equal(t, enabled, ability.Enabled)
		})
	}
}
