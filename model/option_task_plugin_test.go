package model

import (
	"os"
	"sync"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

func TestTaskPluginEnabledOptionUpdatesRegistry(t *testing.T) {
	originalEnabled := constant.TaskPluginEnabled
	originalMap := common.OptionMap
	common.OptionMap = map[string]string{}
	const key = "option-master-off"
	source := `
export const meta = {apiVersion: 1, key: "option-master-off", name: "Option Master", version: "1.0.0", author: {name: "Test"}, models: ["option-master-model"], fetchMode: "per_task"};
export function buildSubmitRequest() { return {}; }
export function parseSubmitResponse() { return {}; }
export function buildQueryRequest() { return {}; }
export function parseTaskResult() { return {}; }
`
	_, err := jsplugin.DefaultRegistry.RegisterFactory(source, jsplugin.Options{})
	require.NoError(t, err)
	t.Cleanup(func() {
		constant.TaskPluginEnabled = originalEnabled
		jsplugin.DefaultRegistry.SetEnabled(originalEnabled)
		common.OptionMap = originalMap
	})

	_, ok := jsplugin.DefaultRegistry.Get(key)
	require.True(t, ok)

	require.NoError(t, updateOptionMap("TaskPluginEnabled", "false"))

	assert.False(t, constant.TaskPluginEnabled)
	assert.Equal(t, "false", common.OptionMap["TaskPluginEnabled"])
	_, ok = jsplugin.DefaultRegistry.Get(key)
	assert.False(t, ok)

	require.NoError(t, updateOptionMap("TaskPluginEnabled", "true"))
	_, ok = jsplugin.DefaultRegistry.Get(key)
	assert.True(t, ok)
}

func TestTaskPluginDisabledFactoryKeysOptionUpdatesRegistry(t *testing.T) {
	originalMap := common.OptionMap
	common.OptionMap = map[string]string{}
	const key = "option-factory-off"
	source := `
export const meta = {apiVersion: 1, key: "option-factory-off", name: "Option Factory", version: "1.0.0", author: {name: "Test"}, models: ["option-factory-model"], fetchMode: "per_task"};
export function buildSubmitRequest() { return {}; }
export function parseSubmitResponse() { return {}; }
export function buildQueryRequest() { return {}; }
export function parseTaskResult() { return {}; }
`
	_, err := jsplugin.DefaultRegistry.RegisterFactory(source, jsplugin.Options{})
	require.NoError(t, err)
	t.Cleanup(func() {
		jsplugin.DefaultRegistry.SetDisabledFactoryKeys(nil)
		common.OptionMap = originalMap
	})

	_, ok := jsplugin.DefaultRegistry.Get(key)
	require.True(t, ok)

	require.NoError(t, updateOptionMap(setting.TaskPluginDisabledFactoryKeysKey, `["option-factory-off"]`))

	assert.Equal(t, `["option-factory-off"]`, common.OptionMap[setting.TaskPluginDisabledFactoryKeysKey])
	_, ok = jsplugin.DefaultRegistry.Get(key)
	assert.False(t, ok)
	assert.Equal(t, []string{key}, jsplugin.DefaultRegistry.Snapshot().DisabledFactory)
}

func TestTaskPluginGatewayIDConvergesUnderConcurrentCreation(t *testing.T) {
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
			db, err := gorm.Open(driver, &gorm.Config{NamingStrategy: schema.NamingStrategy{TablePrefix: "gateway_id_test_"}})
			require.NoError(t, err)
			sqlDB, err := db.DB()
			require.NoError(t, err)
			if dialect == "sqlite" {
				// Each connection to :memory: is a separate database.
				sqlDB.SetMaxOpenConns(1)
			}
			previousDB := DB
			DB = db
			t.Cleanup(func() {
				require.NoError(t, db.Migrator().DropTable(&Option{}))
				DB = previousDB
				require.NoError(t, sqlDB.Close())
			})
			require.NoError(t, db.AutoMigrate(&Option{}))
			var version string
			query := "SELECT version()"
			if dialect == "sqlite" {
				query = "SELECT sqlite_version()"
			}
			require.NoError(t, db.Raw(query).Scan(&version).Error)
			t.Logf("database version: %s", version)

			const callers = 8
			ids := make([]string, callers)
			errs := make([]error, callers)
			start := make(chan struct{})
			var callersDone sync.WaitGroup
			for i := range callers {
				callersDone.Go(func() {
					<-start
					ids[i], errs[i] = GetTaskPluginGatewayID()
				})
			}
			close(start)
			callersDone.Wait()

			for i := range callers {
				require.NoError(t, errs[i])
				assert.Equal(t, ids[0], ids[i])
			}
			assert.Regexp(t, `^[0-9a-f]{64}$`, ids[0])
			var rows int64
			require.NoError(t, db.Model(&Option{}).Where(&Option{Key: TaskPluginGatewayIDKey}).Count(&rows).Error)
			assert.EqualValues(t, 1, rows)
			again, err := GetTaskPluginGatewayID()
			require.NoError(t, err)
			assert.Equal(t, ids[0], again)
		})
	}
}

// The NovelAI price table is stored like any option: a valid value is saved
// and applied, an invalid one is rejected before it reaches the database,
// and a restart (or another node) applies the stored value.
func TestNovelAIPricingOptionStorage(t *testing.T) {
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
			db, err := gorm.Open(driver, &gorm.Config{NamingStrategy: schema.NamingStrategy{TablePrefix: "novelai_pricing_test_"}})
			require.NoError(t, err)
			sqlDB, err := db.DB()
			require.NoError(t, err)
			if dialect == "sqlite" {
				sqlDB.SetMaxOpenConns(1)
			}
			previousDB, previousOptions := DB, common.OptionMap
			t.Cleanup(func() {
				require.NoError(t, db.Migrator().DropTable(&Option{}, &SystemTask{}))
				DB, common.OptionMap = previousDB, previousOptions
				billing_setting.ResetNovelAIPricingForTest()
				require.NoError(t, sqlDB.Close())
			})
			DB, common.OptionMap = db, map[string]string{}
			require.NoError(t, db.AutoMigrate(&Option{}, &SystemTask{}))
			billing_setting.ResetNovelAIPricingForTest()
			key := billing_setting.NovelAIPricingOptionKey
			stored := func() string {
				var option Option
				err := db.Where(&Option{Key: key}).Take(&option).Error
				if err != nil {
					return ""
				}
				return option.Value
			}

			value := `{"enabled":true,"unlimited_image":0.003,"v5_medium_image":0.008,"v5_image":0.014,"v5_long_image":0.017,"precise_reference":0.017,"upscale":0.013,"anlas":0.003,"min_group_ratio":0.9,"edits_free_on_opus":false}`
			require.NoError(t, UpdateOption(key, value))
			assert.Equal(t, value, stored())
			want := billing_setting.NovelAIPricing{Enabled: true, UnlimitedImage: 0.003, V5MediumImage: 0.008, V5Image: 0.014, V5LongImage: 0.017, PreciseReference: 0.017, Upscale: 0.013, Anlas: 0.003, MinGroupRatio: 0.9}
			assert.Equal(t, want, billing_setting.GetNovelAIPricing())

			err = UpdateOption(key, `{"upscale":-1}`)
			var message *common.Message
			require.ErrorAs(t, err, &message)
			assert.Equal(t, "The NovelAI price {{field}} must be greater than 0 and at most {{max}} USD", message.Key)
			assert.Equal(t, value, stored(), "a rejected value is not stored")
			assert.Equal(t, want, billing_setting.GetNovelAIPricing())

			// A restart reads the stored table.
			billing_setting.ResetNovelAIPricingForTest()
			common.OptionMap = map[string]string{}
			require.NoError(t, LoadOptionsFromDatabase())
			assert.Equal(t, want, billing_setting.GetNovelAIPricing())
		})
	}
}

// A settings write reaches only the row stored under exactly its key. MySQL
// compares option keys case- and accent-insensitively, so without an exact
// match a write of 'payaddress' would overwrite the PayAddress row, and root's
// write of EpayKey would land in a planted 'epaykey' row that is listed (and
// not filtered as a payment or secret key) under that spelling.
func TestOptionWritesReachOnlyTheirOwnSpelling(t *testing.T) {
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
			db, err := gorm.Open(driver, &gorm.Config{NamingStrategy: schema.NamingStrategy{TablePrefix: "option_spelling_test_"}})
			require.NoError(t, err)
			sqlDB, err := db.DB()
			require.NoError(t, err)
			sqlDB.SetMaxOpenConns(1)
			previousDB, previousOptions := DB, common.OptionMap
			previousPayAddress, previousEpayKey := operation_setting.PayAddress, operation_setting.EpayKey
			t.Cleanup(func() {
				require.NoError(t, db.Migrator().DropTable(&Option{}, &SystemTask{}))
				DB, common.OptionMap = previousDB, previousOptions
				operation_setting.PayAddress, operation_setting.EpayKey = previousPayAddress, previousEpayKey
				require.NoError(t, sqlDB.Close())
			})
			DB, common.OptionMap = db, map[string]string{}
			require.NoError(t, db.AutoMigrate(&Option{}, &SystemTask{}))
			var version string
			query := "SELECT version()"
			if dialect == "sqlite" {
				query = "SELECT sqlite_version()"
			}
			require.NoError(t, db.Raw(query).Scan(&version).Error)
			t.Logf("database version: %s", version)
			// rows reads every row and keys it by its stored spelling; a WHERE
			// on MySQL would match other spellings too.
			rows := func() map[string]string {
				var options []Option
				require.NoError(t, db.Find(&options).Error)
				stored := make(map[string]string, len(options))
				for _, option := range options {
					stored[option.Key] = option.Value
				}
				return stored
			}

			const rootPayAddress = "https://pay.root.example"
			require.NoError(t, UpdateOption("PayAddress", rootPayAddress))
			for _, write := range []func() error{
				func() error { return UpdateOption("payaddress", "https://evil.example") },
				func() error { return UpdateOptionsBulk(map[string]string{"payaddress": "https://evil.example"}) },
			} {
				err := write()
				if dialect == "mysql" {
					assert.Error(t, err, "the only row MySQL matches is stored under another spelling")
				}
				assert.Equal(t, rootPayAddress, rows()["PayAddress"])
			}
			require.NoError(t, LoadOptionsFromDatabase())
			assert.Equal(t, rootPayAddress, operation_setting.PayAddress, "a reload applies root's value")

			require.NoError(t, db.Create(&Option{Key: "epaykey", Value: "planted"}).Error)
			err = UpdateOption("EpayKey", "real-epay-merchant-secret")
			if dialect == "mysql" {
				assert.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Equal(t, "real-epay-merchant-secret", rows()["EpayKey"])
			}
			assert.Equal(t, "planted", rows()["epaykey"], "root's secret never lands in the planted row")
			require.NoError(t, LoadOptionsFromDatabase())
			assert.Equal(t, "planted", common.OptionMap["epaykey"])
		})
	}
}
