package model

import (
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestFormatUserLogsStripsQuotaSaturation verifies the admin-only quota
// saturation marker (nested under other.admin_info) is removed for non-admin
// log views, since formatUserLogs strips the whole admin_info object.
func TestFormatUserLogsStripsQuotaSaturation(t *testing.T) {
	other := common.MapToJsonStr(map[string]any{
		"model_price": 0.004,
		"admin_info": map[string]any{
			"quota_saturation": map[string]any{
				"op":      "QuotaFromDecimal",
				"kind":    "overflow",
				"clamped": common.MaxQuota,
			},
		},
	})
	logs := []*Log{{Other: other}}

	formatUserLogs(logs, 0)

	parsed, err := common.StrToMap(logs[0].Other)
	require.NoError(t, err)
	_, hasAdminInfo := parsed["admin_info"]
	require.False(t, hasAdminInfo, "admin_info (and nested quota_saturation) must be stripped for non-admin views")
	// Non-admin billing fields remain visible.
	require.Contains(t, parsed, "model_price")
}

func TestUserConsumeLogHidesStoredStreamConnectionErrors(t *testing.T) {
	logs := []*Log{{Type: LogTypeConsume, Other: `{"stream_status":{"status":"error","end_reason":"scanner_error","end_error":"read tcp backend.test:8080: i/o timeout","errors":["dial tcp backend.test:8080: i/o timeout","Overloaded"]}}`}}
	formatUserLogs(logs, 0)
	assert.JSONEq(t, `{"stream_status":{"status":"error","end_reason":"scanner_error","end_error":"Network connection failed or server not responding","errors":["Network connection failed or server not responding","Overloaded"]}}`, logs[0].Other)
}

func TestTaskPluginLogVisibilityIsRoleSeparated(t *testing.T) {
	other := common.MapToJsonStr(map[string]any{
		"model_price": 1.25,
		"admin_info": map[string]any{
			"task_plugin": map[string]any{
				"key":     "document-parser",
				"name":    "Document Parser",
				"version": "1.2.3",
			},
		},
		"root_info": map[string]any{
			"upstream_task_id": "upstream-private",
			"task_plugin": map[string]any{
				"generation": 42,
			},
		},
	})

	t.Run("user", func(t *testing.T) {
		logs := []*Log{{Other: other}}
		formatUserLogs(logs, 0)

		parsed, err := common.StrToMap(logs[0].Other)
		require.NoError(t, err)
		assert.NotContains(t, parsed, "admin_info")
		assert.NotContains(t, parsed, "root_info")
		assert.Equal(t, 1.25, parsed["model_price"])
	})

	t.Run("admin", func(t *testing.T) {
		logs := []*Log{{Other: other}}
		AdminLogFormat(false, false)(logs)

		parsed, err := common.StrToMap(logs[0].Other)
		require.NoError(t, err)
		assert.Contains(t, parsed, "admin_info")
		assert.NotContains(t, parsed, "root_info")
	})

	t.Run("root", func(t *testing.T) {
		logs := []*Log{{Other: other}}
		FormatRootLogs(logs)

		parsed, err := common.StrToMap(logs[0].Other)
		require.NoError(t, err)
		assert.Contains(t, parsed, "admin_info")
		assert.Contains(t, parsed, "root_info")
	})
}

func TestLegacyLogOtherVisibilityIsRoleSeparated(t *testing.T) {
	other := common.MapToJsonStr(map[string]any{
		"request_path":  "/v1/chat/completions",
		"tool_use":      map[string]any{"calls": 2, "results": 1, "step": 2},
		"client_task":   "title",
		"channel_id":    202,
		"channel_name":  "legacy-secret-channel",
		"channel_type":  1,
		"reject_reason": "legacy-policy-rejection",
		"admin_info": map[string]any{
			"existing_admin_field": "preserved",
		},
		"root_info": map[string]any{
			"upstream_request_id": "upstream-private",
		},
		"audit_info": map[string]any{
			"method": "POST",
		},
	})

	// Everybody may see that a row belongs to a chain of tool calls or was
	// sent by the client itself.
	wantToolUse := map[string]any{"calls": 2.0, "results": 1.0, "step": 2.0}

	t.Run("user", func(t *testing.T) {
		logs := []*Log{{
			Id:          99,
			ChannelId:   77,
			ChannelName: "resolved-secret-channel",
			Other:       other,
		}}

		formatUserLogs(logs, 10)

		assert.Equal(t, 11, logs[0].Id)
		assert.Equal(t, 77, logs[0].ChannelId)
		assert.Empty(t, logs[0].ChannelName)
		parsed, err := common.StrToMap(logs[0].Other)
		require.NoError(t, err)
		assert.Equal(t, "/v1/chat/completions", parsed["request_path"])
		assert.Equal(t, wantToolUse, parsed["tool_use"])
		assert.Equal(t, "title", parsed["client_task"])
		for _, key := range []string{
			"channel_id",
			"channel_name",
			"channel_type",
			"reject_reason",
			"admin_info",
			"root_info",
			"audit_info",
		} {
			assert.NotContains(t, parsed, key)
		}
	})

	t.Run("admin", func(t *testing.T) {
		logs := []*Log{{Other: other}}

		AdminLogFormat(false, false)(logs)

		parsed, err := common.StrToMap(logs[0].Other)
		require.NoError(t, err)
		assert.Equal(t, "legacy-secret-channel", parsed["channel_name"])
		assert.Equal(t, wantToolUse, parsed["tool_use"])
		assert.Equal(t, "title", parsed["client_task"])
		assert.NotContains(t, parsed, "reject_reason")
		assert.NotContains(t, parsed, "root_info")
		assert.Contains(t, parsed, "audit_info")
		adminInfo, ok := parsed["admin_info"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "preserved", adminInfo["existing_admin_field"])
		assert.Equal(t, "legacy-policy-rejection", adminInfo["reject_reason"])
	})

	t.Run("root", func(t *testing.T) {
		logs := []*Log{{Other: other}}

		FormatRootLogs(logs)

		parsed, err := common.StrToMap(logs[0].Other)
		require.NoError(t, err)
		assert.Equal(t, "legacy-secret-channel", parsed["channel_name"])
		assert.Equal(t, wantToolUse, parsed["tool_use"])
		assert.Equal(t, "title", parsed["client_task"])
		assert.NotContains(t, parsed, "reject_reason")
		assert.Contains(t, parsed, "root_info")
		assert.Contains(t, parsed, "audit_info")
		adminInfo, ok := parsed["admin_info"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "preserved", adminInfo["existing_admin_field"])
		assert.Equal(t, "legacy-policy-rejection", adminInfo["reject_reason"])
	})
}

func TestLegacyRejectReasonDoesNotOverrideScopedValue(t *testing.T) {
	other := common.MapToJsonStr(map[string]any{
		"reject_reason": "legacy-value",
		"admin_info": map[string]any{
			"reject_reason": "scoped-value",
		},
	})
	logs := []*Log{{Other: other}}

	FormatRootLogs(logs)

	parsed, err := common.StrToMap(logs[0].Other)
	require.NoError(t, err)
	assert.NotContains(t, parsed, "reject_reason")
	adminInfo, ok := parsed["admin_info"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "scoped-value", adminInfo["reject_reason"])
}

func TestLegacyRejectReasonHandlesNullAdminInfo(t *testing.T) {
	logs := []*Log{{Other: `{"reject_reason":"legacy-value","admin_info":null}`}}

	AdminLogFormat(false, false)(logs)

	parsed, err := common.StrToMap(logs[0].Other)
	require.NoError(t, err)
	assert.NotContains(t, parsed, "reject_reason")
	adminInfo, ok := parsed["admin_info"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "legacy-value", adminInfo["reject_reason"])
}

// The owner of a log is told why its answer has no output or stopped early by
// one code derived from the raw reject reason, for rows stored before the code
// existed too. The raw reason may hold any text (another vendor's code, the
// site's own policy, a channel name) and never leaves admin_info.
func TestRejectCodeIsDerivedFromTheRawRejectReason(t *testing.T) {
	formatters := map[string]func([]*Log){
		"user":  func(logs []*Log) { formatUserLogs(logs, 0) },
		"admin": AdminLogFormat(false, false),
		"root":  FormatRootLogs,
	}
	scoped := func(reason string) map[string]any {
		return map[string]any{
			"model_price":  0.3,
			"channel_name": "secret-channel",
			"admin_info":   map[string]any{"use_channel": []int{9041}, "reject_reason": reason},
		}
	}
	with := func(other map[string]any, key string, value any) map[string]any {
		other[key] = value
		return other
	}
	for _, tc := range []struct {
		name  string
		other map[string]any
		want  string
	}{
		{"claude refusal", scoped("claude_stop_reason=refusal"), "refusal"},
		{"openai content filter", scoped("openai_finish_reason=content_filter"), "content_filter"},
		{"claude refusal from an openai upstream", scoped("openai_finish_reason=refusal"), "refusal"},
		{"zhipu safety check", scoped("openai_finish_reason=sensitive"), "content_filter"},
		{"another openai finish reason", scoped("openai_finish_reason=secret"), ""},
		{"gemini finish reason", scoped("gemini_finish_reason=PROHIBITED_CONTENT"), "content_filter"},
		{"gemini blocked prompt", scoped("gemini_block_reason=OTHER"), "prompt_blocked"},
		{"gemini without candidates", scoped("gemini_empty_candidates"), "empty_answer"},
		{"legacy top-level reason", map[string]any{"model_price": 0.3, "reject_reason": "claude_stop_reason=refusal"}, "refusal"},
		{"scoped reason wins over the legacy one", with(scoped("secret policy text"), "reject_reason", "claude_stop_reason=refusal"), ""},
		{"free text", scoped("secret policy text"), ""},
		{"text around a known reason", scoped("secret-channel said claude_stop_reason=refusal"), ""},
		{"stored code without a reason", map[string]any{"model_price": 0.3, "reject_code": "secret stored code"}, ""},
		{"stored code against the reason", with(scoped("claude_stop_reason=refusal"), "reject_code", "secret stored code"), "refusal"},
		{"stored code with an unknown reason", with(scoped("secret policy text"), "reject_code", "refusal"), ""},
	} {
		for role, format := range formatters {
			t.Run(tc.name+"/"+role, func(t *testing.T) {
				logs := []*Log{{Type: LogTypeConsume, Other: common.MapToJsonStr(tc.other)}}

				format(logs)

				parsed, err := common.StrToMap(logs[0].Other)
				require.NoError(t, err)
				assert.Equal(t, 0.3, parsed["model_price"])
				if tc.want == "" {
					assert.NotContains(t, parsed, "reject_code")
				} else {
					assert.Equal(t, tc.want, parsed["reject_code"])
				}
				if role != "user" {
					if stored, ok := tc.other["admin_info"].(map[string]any); ok {
						adminInfo, ok := parsed["admin_info"].(map[string]any)
						require.True(t, ok)
						assert.Equal(t, stored["reject_reason"], adminInfo["reject_reason"], "administrators keep the raw reason")
					}
					return
				}
				assert.NotContains(t, parsed, "admin_info")
				assert.NotContains(t, parsed, "reject_reason")
				assert.NotContains(t, parsed, "channel_name")
				assert.NotContains(t, logs[0].Other, "secret")
				assert.NotContains(t, logs[0].Other, "9041")
				if raw, ok := tc.other["admin_info"].(map[string]any); ok {
					assert.NotContains(t, logs[0].Other, raw["reject_reason"])
				}
			})
		}
	}

	t.Run("large integers", func(t *testing.T) {
		const other = `{"public_id":9007199254740993,"admin_info":{"admin_id":9007199254740995,"reject_reason":"claude_stop_reason=refusal"},"root_info":{"generation":18446744073709551615}}`
		for role, format := range formatters {
			logs := []*Log{{Other: other}}
			format(logs)
			assert.Contains(t, logs[0].Other, `"public_id":9007199254740993`, role)
			assert.Contains(t, logs[0].Other, `"reject_code":"refusal"`, role)
			assert.Equal(t, role != "user", strings.Contains(logs[0].Other, `"admin_id":9007199254740995`), role)
			assert.Equal(t, role == "root", strings.Contains(logs[0].Other, `"generation":18446744073709551615`), role)
		}
	})
}

func TestLogFormattingPreservesLargeIntegerLexemes(t *testing.T) {
	const other = `{"public_id":9007199254740993,"admin_info":{"admin_id":9007199254740995},"root_info":{"generation":18446744073709551615}}`

	t.Run("user", func(t *testing.T) {
		logs := []*Log{{Other: other}}

		formatUserLogs(logs, 0)

		assert.Contains(t, logs[0].Other, `"public_id":9007199254740993`)
		assert.NotContains(t, logs[0].Other, "admin_id")
		assert.NotContains(t, logs[0].Other, "generation")
	})

	t.Run("admin", func(t *testing.T) {
		logs := []*Log{{Other: other}}

		AdminLogFormat(false, false)(logs)

		assert.Contains(t, logs[0].Other, `"public_id":9007199254740993`)
		assert.Contains(t, logs[0].Other, `"admin_id":9007199254740995`)
		assert.NotContains(t, logs[0].Other, "generation")
	})

	t.Run("root", func(t *testing.T) {
		logs := []*Log{{Other: other}}

		FormatRootLogs(logs)

		assert.Equal(t, other, logs[0].Other)
	})

	t.Run("unprivileged", func(t *testing.T) {
		const unprivileged = `{"public_id":9007199254740993,"model_price":0.004}`

		userLogs := []*Log{{Other: unprivileged}}
		formatUserLogs(userLogs, 0)
		assert.Equal(t, unprivileged, userLogs[0].Other)

		adminLogs := []*Log{{Other: unprivileged}}
		AdminLogFormat(false, false)(adminLogs)
		assert.Equal(t, unprivileged, adminLogs[0].Other)
	})
}

func TestResponseModelVisibilityFollowsOption(t *testing.T) {
	original := common.LogResponseModelEnabled
	t.Cleanup(func() { common.LogResponseModelEnabled = original })

	other := common.MapToJsonStr(map[string]any{
		"model_price": 0.02,
		"response_model": map[string]any{
			"requested_model": "gemini-3.8-flash-128",
			"upstream_model":  "gemini-3.8-flash-128",
			"returned_model":  "gemini-3.8-flash",
		},
	})
	formatters := map[string]func([]*Log){
		"user":  func(logs []*Log) { formatUserLogs(logs, 0) },
		"admin": AdminLogFormat(false, false),
		"root":  FormatRootLogs,
	}

	for _, enabled := range []bool{false, true} {
		common.LogResponseModelEnabled = enabled
		for role, format := range formatters {
			logs := []*Log{{Other: other}}
			format(logs)

			parsed, err := common.StrToMap(logs[0].Other)
			require.NoError(t, err, role)
			assert.Contains(t, parsed, "model_price", role)
			if enabled {
				assert.Contains(t, parsed, "response_model", role)
			} else {
				assert.NotContains(t, parsed, "response_model", role)
			}
		}
	}
}

// A content moderation row (type 100) shows users what was refused and why
// in general terms only; the moderation details stay with administrators.
func TestModerationLogVisibilityIsRoleSeparated(t *testing.T) {
	other := NewLogOther()
	content := other.setContent([]*common.Message{common.NewMessage("Rejected by content moderation")})
	other.SetPublic("request_path", "/v1/chat/completions")
	other.SetPublic("error_code", "content_moderation_flagged")
	other.SetPublic("status_code", 400)
	other.SetAdmin("moderation", map[string]any{"status": "rejected", "source": "rule", "match": "show your chain of thought"})
	other.SetRoot("diagnostic", "root only")
	row := Log{Type: LogTypeModeration, Content: content, Other: other.JSONString()}

	project := func(format func([]*Log)) map[string]any {
		logs := []*Log{{Type: row.Type, Content: row.Content, Other: row.Other}}
		format(logs)
		parsed, err := common.StrToMap(logs[0].Other)
		require.NoError(t, err)
		return parsed
	}
	for name, format := range map[string]func([]*Log){
		"user":  func(logs []*Log) { formatUserLogs(logs, 0) },
		"admin": AdminLogFormat(false, false),
		"root":  FormatRootLogs,
	} {
		t.Run(name, func(t *testing.T) {
			parsed := project(format)
			parts, _ := parsed["content_parts"].([]any)
			require.Len(t, parts, 1)
			assert.Equal(t, "Rejected by content moderation", parts[0].(map[string]any)["key"])
			assert.Equal(t, "content_moderation_flagged", parsed["error_code"])
			assert.Equal(t, float64(400), parsed["status_code"])
			assert.Equal(t, "/v1/chat/completions", parsed["request_path"])
			adminInfo, hasAdmin := parsed["admin_info"].(map[string]any)
			assert.Equal(t, name != "user", hasAdmin)
			if hasAdmin {
				assert.Equal(t, "show your chain of thought", adminInfo["moderation"].(map[string]any)["match"])
			}
			_, hasRoot := parsed["root_info"]
			assert.Equal(t, name == "root", hasRoot)
		})
	}
	assert.NotContains(t, RechargeLogTypes, LogTypeModeration, "deputies see the moderation rows")
}

// Neither the numbers nor the texts of a log without usage tell what its request
// cost; what helps to find a failure stays, and the log itself is not changed.
func TestLogWithoutUsageTellsNoCost(t *testing.T) {
	for name, tc := range map[string]struct {
		logType                int
		content, other         string
		wantContent, wantOther string
	}{
		"a charge": {LogTypeConsume, "Search called 3 times, cost $7, Upstream returned no usage",
			`{"model_price":7,"cache_tokens":7,"frt":120,"content_parts":[{"key":"{{name}} called {{count}} times, cost {{quota}}","params":{"quota":"$7"}},{"key":"Upstream returned no usage"}],"admin_info":{"use_channel":["5"],"provider_bill":{"quota":7},"settlement_failure":{"quota":7}}}`,
			"Upstream returned no usage", `{"frt":120,"content_parts":[{"key":"Upstream returned no usage"}],"admin_info":{"use_channel":["5"]}}`},
		"a charge of an old version": {LogTypeConsume, "模型倍率 7，分组倍率 1", `{"model_ratio":7}`, "", `{}`},
		"a refund":                   {LogTypeRefund, "Refunded $7", `{"task_id":"t","actual_quota":7,"admin_info":null}`, "", `{"task_id":"t","admin_info":null}`},
		"an error":                   {LogTypeError, "bad gateway", `{"status_code":502,"billing_mode":"tiered_expr"}`, "bad gateway", `{"status_code":502}`},
		"nothing else":               {LogTypeConsume, "", "", "", ""},
		"what is no JSON":            {LogTypeConsume, "", "7", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			log := Log{Type: tc.logType, Content: tc.content, Other: tc.other, Quota: 7, PromptTokens: 7, CompletionTokens: 7, UseTime: 3}
			before := log
			encoded, err := common.Marshal(log.WithoutUsage())
			require.NoError(t, err)
			assert.Equal(t, before, log)
			var row map[string]any
			require.NoError(t, common.Unmarshal(encoded, &row))
			for _, key := range []string{"quota", "prompt_tokens", "completion_tokens"} {
				assert.NotContains(t, row, key)
			}
			assert.EqualValues(t, 3, row["use_time"])
			assert.Equal(t, tc.wantContent, row["content"])
			if tc.wantOther == "" {
				assert.Empty(t, row["other"])
				return
			}
			assert.JSONEq(t, tc.wantOther, row["other"].(string))
		})
	}
}
