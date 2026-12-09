package model

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	filterdto "github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestChannelValidateSettingsRejectsInvalidHTTPTransport(t *testing.T) {
	tests := []struct {
		name    string
		setting dto.ChannelSettings
		wantErr string
	}{
		{
			name:    "auto with shards is valid",
			setting: dto.ChannelSettings{HTTPProtocol: "auto", HTTP2ConnectionShards: 4},
		},
		{
			name:    "http1 with shards greater than one rejected",
			setting: dto.ChannelSettings{HTTPProtocol: "http1", HTTP2ConnectionShards: 2},
			wantErr: "http2_connection_shards",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			channel := &Channel{}
			channel.SetSetting(tt.setting)
			err := channel.ValidateSettings()
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

// Saving a NovelAI channel rejects a queue limit per key that is not a whole
// number from 0 to 100.
func TestChannelValidateSettingsBoundsTheNovelAIQueueLimit(t *testing.T) {
	for settings, wantErr := range map[string]string{
		`{"novelai_queue_limit":0}`:   "",
		`{"novelai_queue_limit":100}`: "",
		`{"novelai_queue_limit":101}`: "novelai_queue_limit must be between 0 and 100",
		`{"novelai_queue_limit":-1}`:  "novelai_queue_limit must be between 0 and 100",
		`{"novelai_queue_limit":2.5}`: "novelai_queue_limit",
	} {
		t.Run(settings, func(t *testing.T) {
			channel := &Channel{Type: constant.ChannelTypeNovelAI, OtherSettings: settings}
			err := channel.ValidateSettings()
			if wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), wantErr)
		})
	}
}

// Saving a channel takes the NovelAI free fallback as a boolean only, and a
// rejected value names the field.
func TestChannelValidateSettingsChecksTheNovelAIFreeFallback(t *testing.T) {
	for settings, wantErr := range map[string]string{
		`{"novelai_free_fallback":true}`:  "",
		`{"novelai_free_fallback":false}`: "",
		`{"novelai_free_fallback":"yes"}`: "novelai_free_fallback",
		`{"novelai_free_fallback":1}`:     "novelai_free_fallback",
	} {
		t.Run(settings, func(t *testing.T) {
			channel := &Channel{Type: constant.ChannelTypeNovelAI, OtherSettings: settings}
			err := channel.ValidateSettings()
			if wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), wantErr)
		})
	}
}

// Saving a NovelAI channel rejects a message for an account out of Anlas
// over 500 characters once trimmed, or one that is not a string, naming the
// field; blank and 500 characters are accepted.
func TestChannelValidateSettingsBoundsTheNovelAINoAnlasMessage(t *testing.T) {
	long := strings.Repeat("额", 500)
	for settings, wantErr := range map[string]string{
		`{}`:                                 "",
		`{"novelai_no_anlas_message":"   "}`: "",
		`{"novelai_no_anlas_message":"  ` + long + `  "}`: "",
		`{"novelai_no_anlas_message":"` + long + `x"}`:    "novelai_no_anlas_message must be at most 500 characters",
		`{"novelai_no_anlas_message":42}`:                 "novelai_no_anlas_message",
	} {
		t.Run(settings[:min(len(settings), 80)], func(t *testing.T) {
			channel := &Channel{Type: constant.ChannelTypeNovelAI, OtherSettings: settings}
			err := channel.ValidateSettings()
			if wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), wantErr)
		})
	}
}

// Saving a MiniMax channel checks its voice mapping (the rules themselves
// are covered in relaykit/dto), naming the field, and rejects one that is
// not an object of strings.
func TestChannelValidateSettingsChecksTheMiniMaxVoiceMapping(t *testing.T) {
	for settings, wantErr := range map[string]string{
		`{"minimax_voice_mapping":{"alloy":"female-shaonv","Narrator":"audiobook_male_1"}}`: "",
		`{"minimax_voice_mapping":{"Alloy":"female-shaonv","alloy":"female-yujie"}}`:        "minimax_voice_mapping has both",
		`{"minimax_voice_mapping":{"alloy":42}}`:                                            "minimax_voice_mapping",
		`{"minimax_voice_mapping":["alloy"]}`:                                               "minimax_voice_mapping",
	} {
		t.Run(settings, func(t *testing.T) {
			channel := &Channel{Type: constant.ChannelTypeMiniMax, OtherSettings: settings}
			err := channel.ValidateSettings()
			if wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), wantErr)
		})
	}
}

// Saving any channel rejects an upstream balance error message over 500
// characters once trimmed and a status outside 400 to 599, naming the field;
// the switch alone, a blank message and the default status are accepted.
func TestChannelValidateSettingsBoundsTheUpstreamQuotaError(t *testing.T) {
	long := strings.Repeat("额", 500)
	for settings, wantErr := range map[string]string{
		`{}`: "",
		`{"upstream_quota_error_mask_enabled":true}`:                                          "",
		`{"upstream_quota_error_message":"  ` + long + `  "}`:                                 "",
		`{"upstream_quota_error_message":"` + long + `x"}`:                                    "upstream_quota_error_message must be at most 500 characters",
		`{"upstream_quota_error_status_code":0}`:                                              "",
		`{"upstream_quota_error_status_code":400}`:                                            "",
		`{"upstream_quota_error_status_code":599}`:                                            "",
		`{"upstream_quota_error_status_code":399}`:                                            "upstream_quota_error_status_code must be between 400 and 599",
		`{"upstream_quota_error_status_code":600}`:                                            "upstream_quota_error_status_code must be between 400 and 599",
		`{"upstream_quota_error_mask_enabled":true,"upstream_quota_error_status_code":"403"}`: "upstream_quota_error_status_code",
	} {
		t.Run(settings[:min(len(settings), 80)], func(t *testing.T) {
			channel := &Channel{Type: constant.ChannelTypeOpenAI, OtherSettings: settings}
			err := channel.ValidateSettings()
			if wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), wantErr)
		})
	}
}

// Saving a channel rejects free key settings outside their range, naming the
// field; the defaults and a channel that saves none are accepted.
func TestChannelValidateSettingsBoundsTheGeminiFreeKeySettings(t *testing.T) {
	for settings, wantErr := range map[string]string{
		`{}`:                               "",
		`{"gemini_free_key_enabled":true}`: "",
		`{"gemini_free_key_token_counter":"local"}`:                                         "",
		`{"gemini_free_key_token_counter":"x"}`:                                             "gemini_free_key_token_counter must be count_tokens or local",
		`{"gemini_free_key_max_attempts":10}`:                                               "",
		`{"gemini_free_key_max_attempts":11}`:                                               "gemini_free_key_max_attempts must be between 1 and 10",
		`{"gemini_free_key_model_limits":[{"model":"gemini-x","rpm":5,"tpm":0,"rpd":-1}]}`:  "",
		`{"gemini_free_key_model_limits":[{"model":"gemini-x","rpm":-2,"tpm":0,"rpd":-1}]}`: "gemini_free_key_model_limits[0].rpm must be between -1 and 1000000000",
		`{"gemini_free_key_model_limits":[{"model":"gemini-x","rpm":1,"tpm":1,"rpd":1},{"model":"GEMINI-X","rpm":1,"tpm":1,"rpd":1}]}`: "is listed more than once",
		`{"gemini_free_key_model_limits":[{"model":"gemini-x","rpm":1.5,"tpm":1,"rpd":1}]}`:                                            "rpm",
	} {
		t.Run(settings[:min(len(settings), 80)], func(t *testing.T) {
			channel := &Channel{Type: constant.ChannelTypeGemini, OtherSettings: settings}
			err := channel.ValidateSettings()
			if wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), wantErr)
		})
	}
	defaults, err := common.Marshal(dto.ChannelOtherSettings{GeminiFreeKeyEnabled: true, GeminiFreeKeyModelLimits: dto.DefaultGeminiFreeKeyModelLimits()})
	require.NoError(t, err)
	assert.NoError(t, (&Channel{Type: constant.ChannelTypeGemini, OtherSettings: string(defaults)}).ValidateSettings())
}

// Saving a channel rejects moderation settings that are malformed or of the
// wrong JSON type, naming the field; a full valid example is accepted.
func TestChannelValidateSettingsBoundsTheModerationSettings(t *testing.T) {
	for settings, wantErr := range map[string]string{
		`{}`:                                                        "",
		`{"moderation_max_chars":0}`:                                "",
		`{"moderation_max_chars":999}`:                              "moderation_max_chars must be 0 or between 1000 and 200000",
		`{"moderation_max_chars":"10000"}`:                          "moderation_max_chars",
		`{"moderation_timeout_seconds":61}`:                         "moderation_timeout_seconds must be 0 or between 1 and 60",
		`{"moderation_rules":{}}`:                                   "moderation_rules",
		`{"moderation_rule_presets":"x"}`:                           "moderation_rule_presets",
		`{"moderation_rule_presets":[]}`:                            "",
		`{"moderation_categories":["nsfw"]}`:                        `moderation_categories[0] "nsfw" is not an OpenAI moderation category`,
		`{"moderation_rules":[{"type":"regex","pattern":"(?=a)"}]}`: "moderation_rules[0].pattern is not a valid regular expression",
		`{"moderation_enabled":true,"moderation_fail_open":true,"moderation_categories":["sexual","violence"],"moderation_skip_images":true,"moderation_max_chars":20000,"moderation_timeout_seconds":5,"moderation_rule_presets":["en-reveal-cot","zh-reveal-cot"],"moderation_rules":[{"name":"cot","type":"keyword","pattern":"思维链"},{"type":"regex","pattern":"reveal\\s+your","case_sensitive":true}],"send_safety_identifier":true}`: "",
	} {
		t.Run(settings[:min(len(settings), 80)], func(t *testing.T) {
			channel := &Channel{Type: constant.ChannelTypeOpenAI, OtherSettings: settings}
			err := channel.ValidateSettings()
			if wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), wantErr)
		})
	}
}

func TestAdvancedCustomChannelRequiresModelListRouteOnlyWhenUpdateChecksEnabled(t *testing.T) {
	inferenceRoute := dto.AdvancedCustomRoute{
		IncomingPath: "/v1/chat/completions",
		UpstreamPath: "/v1/chat/completions",
		Converter:    "none",
	}

	tests := []struct {
		name          string
		checksEnabled bool
		routes        []dto.AdvancedCustomRoute
		wantErr       string
	}{
		{
			name:   "legacy channel without discovery route remains valid",
			routes: []dto.AdvancedCustomRoute{inferenceRoute},
		},
		{
			name:          "enabled checks require discovery route",
			checksEnabled: true,
			routes:        []dto.AdvancedCustomRoute{inferenceRoute},
			wantErr:       dto.AdvancedCustomModelListPath,
		},
		{
			name:          "enabled checks accept discovery route",
			checksEnabled: true,
			routes: []dto.AdvancedCustomRoute{
				inferenceRoute,
				{
					IncomingPath: dto.AdvancedCustomModelListPath,
					UpstreamPath: dto.AdvancedCustomModelListPath,
					Converter:    "none",
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			channel := &Channel{Type: constant.ChannelTypeAdvancedCustom}
			channel.SetOtherSettings(dto.ChannelOtherSettings{
				UpstreamModelUpdateCheckEnabled: tt.checksEnabled,
				AdvancedCustom: &dto.AdvancedCustomConfig{
					Routes: tt.routes,
				},
			})

			err := channel.ValidateSettings()
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestInferencePresetSettingsAndDatabaseRoundTrip(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			var driver gorm.Dialector
			switch dialect {
			case "sqlite":
				driver = sqlite.Open(filepath.Join(t.TempDir(), "presets.db"))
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
			db, err := gorm.Open(driver, &gorm.Config{})
			require.NoError(t, err)
			sqlDB, err := db.DB()
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
			table := db.Table("inference_preset_channels").Session(&gorm.Session{})
			require.NoError(t, table.AutoMigrate(&Channel{}))
			t.Cleanup(func() { require.NoError(t, db.Migrator().DropTable("inference_preset_channels")) })
			var version string
			if dialect == "sqlite" {
				require.NoError(t, db.Raw("select sqlite_version()").Scan(&version).Error)
			} else {
				require.NoError(t, db.Raw("select version()").Scan(&version).Error)
			}
			t.Logf("%s version: %s", dialect, version)
			for _, channelType := range []int{constant.ChannelTypeVLLM, constant.ChannelTypeSGLang} {
				t.Run(fmt.Sprint(channelType), func(t *testing.T) {
					channel := &Channel{Type: channelType, Key: "EMPTY", Name: "inference", Status: common.ChannelStatusEnabled}
					require.NoError(t, channel.ValidateSettings())
					require.NotNil(t, channel.GetOtherSettings().AdvancedCustom)
					require.NoError(t, table.Create(channel).Error)
					for range 2 {
						var loaded Channel
						require.NoError(t, table.First(&loaded, channel.Id).Error)
						assert.Equal(t, channelType, loaded.Type)
						assert.Empty(t, loaded.OtherSettings)
						defaults := loaded.GetOtherSettings().AdvancedCustom
						require.NotNil(t, defaults)
						assert.True(t, defaults.SupportsPath("/v1/messages"))
						assert.Empty(t, loaded.OtherSettings, "reading defaults must not rewrite saved settings")
						defaults.Routes[0].UpstreamPath = "/changed-locally"
						assert.Equal(t, "/v1/chat/completions", loaded.GetOtherSettings().AdvancedCustom.Routes[0].UpstreamPath)
					}
					settings := dto.ChannelOtherSettings{AdvancedCustom: &dto.AdvancedCustomConfig{Routes: []dto.AdvancedCustomRoute{{IncomingPath: "/v1/chat/completions", UpstreamPath: "/custom/chat", Models: []string{"allowed"}, Auth: &dto.AdvancedCustomRouteAuth{Type: "none"}}}}}
					channel.SetOtherSettings(settings)
					require.NoError(t, channel.ValidateSettings())
					require.NoError(t, table.Save(channel).Error)
					for range 2 {
						var loaded Channel
						require.NoError(t, table.First(&loaded, channel.Id).Error)
						actual := loaded.GetOtherSettings().AdvancedCustom
						require.Equal(t, common.GetAdvancedCustomPreset(channelType), actual, "named channels must ignore editable advanced_custom overrides")
						assert.Equal(t, channel.OtherSettings, loaded.OtherSettings)
						for _, tc := range []struct {
							path, model string
							allowed     bool
						}{
							{"/v1/chat/completions", "allowed", true},
							{"/v1/chat/completions", "other", true},
							{"/v1/messages", "allowed", true},
							{"/v1/images/generations", "allowed", false},
						} {
							ok, _ := ChannelSatisfiesFilters(&loaded, tc.model, []filterdto.ChannelFilter{{Kind: filterdto.FilterRequestPath, RequestPath: tc.path}})
							assert.Equal(t, tc.allowed, ok)
						}
						endpoints := getPricingEndpointTypesForAbility(AbilityWithChannel{ChannelType: channelType, Ability: Ability{Model: "allowed", ChannelId: loaded.Id}}, map[int]*dto.AdvancedCustomConfig{loaded.Id: actual})
						expectedEndpoints := []constant.EndpointType{constant.EndpointTypeOpenAI, constant.EndpointTypeOpenAIResponse, constant.EndpointTypeAnthropic, constant.EndpointTypeEmbeddings}
						if channelType == constant.ChannelTypeSGLang {
							expectedEndpoints = append(expectedEndpoints, constant.EndpointTypeJinaRerank)
						}
						assert.ElementsMatch(t, expectedEndpoints, endpoints)
					}
				})
			}
		})
	}
}
