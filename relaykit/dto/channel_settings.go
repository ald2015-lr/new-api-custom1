package dto

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/MoeForge/moego/regexp"
	"github.com/QuantumNous/new-api/relaykit/types"
)

type ChannelSettings struct {
	TaskPluginKey             string `json:"task_plugin_key,omitempty"`
	ForceFormat               bool   `json:"force_format,omitempty"`
	ThinkingToContent         bool   `json:"thinking_to_content,omitempty"`
	Proxy                     string `json:"proxy"`
	PassThroughBodyEnabled    bool   `json:"pass_through_body_enabled,omitempty"`
	ResponsesWebSocketEnabled bool   `json:"responses_websocket_enabled,omitempty"`
	SystemPrompt              string `json:"system_prompt,omitempty"`
	SystemPromptOverride      bool   `json:"system_prompt_override,omitempty"`
	// TaskExtendPluginKeys lists the task plugins a New API channel (type 60)
	// is extended with. The upstream gateway may host many plugins, so the
	// channel serves every listed plugin's models while the request still pins
	// the executing plugin. TaskPluginKey remains the single type-61 binding
	// and stays valid on a New API channel as well.
	TaskExtendPluginKeys []string `json:"task_extend_plugin_keys,omitempty"`
	// HTTPProtocol controls outbound HTTP version negotiation for this channel.
	// Accepted values: "", "auto" (default), "http1".
	HTTPProtocol string `json:"http_protocol,omitempty"`
	// HTTP2ConnectionShards spreads HTTP/2 traffic across N independent transports
	// (1-8). Zero/unset means 1. Ignored when HTTPProtocol is "http1".
	HTTP2ConnectionShards int `json:"http2_connection_shards,omitempty"`
	// TLSInsecureSkipVerify accepts upstream certificates that fail
	// verification, such as self-signed ones, for this channel only.
	TLSInsecureSkipVerify bool `json:"tls_insecure_skip_verify,omitempty"`
	// RequestPlugins lists the request plugin instances the channel binds,
	// by instance id, in run order.
	RequestPlugins []string `json:"request_plugins,omitempty"`
}

// BindsTaskPlugin reports whether the channel is bound to the task plugin,
// either through the single binding or the New API extension list.
func (s ChannelSettings) BindsTaskPlugin(key string) bool {
	if key == "" {
		return false
	}
	return s.TaskPluginKey == key || slices.Contains(s.TaskExtendPluginKeys, key)
}

// TaskPluginBindings returns the sorted, de-duplicated set of task plugins the
// channel binds through either field, so callers can compare bindings as a set.
func (s ChannelSettings) TaskPluginBindings() []string {
	bindings := make([]string, 0, len(s.TaskExtendPluginKeys)+1)
	if s.TaskPluginKey != "" {
		bindings = append(bindings, s.TaskPluginKey)
	}
	for _, key := range s.TaskExtendPluginKeys {
		if key != "" && !slices.Contains(bindings, key) {
			bindings = append(bindings, key)
		}
	}
	slices.Sort(bindings)
	return bindings
}

const (
	HTTPProtocolAuto         = "auto"
	HTTPProtocolHTTP1        = "http1"
	MaxHTTP2ConnectionShards = 8
)

// ValidateHTTPTransport validates save-time HTTP transport channel settings.
func (s *ChannelSettings) ValidateHTTPTransport() error {
	if s == nil {
		return nil
	}
	protocol := strings.ToLower(strings.TrimSpace(s.HTTPProtocol))
	switch protocol {
	case "", HTTPProtocolAuto, HTTPProtocolHTTP1:
	default:
		return fmt.Errorf("invalid http_protocol: %s", s.HTTPProtocol)
	}
	if s.HTTP2ConnectionShards < 0 || s.HTTP2ConnectionShards > MaxHTTP2ConnectionShards {
		return fmt.Errorf("invalid http2_connection_shards: %d", s.HTTP2ConnectionShards)
	}
	if protocol == HTTPProtocolHTTP1 && s.HTTP2ConnectionShards > 1 {
		return fmt.Errorf("http2_connection_shards must be 1 when http_protocol is http1")
	}
	return nil
}

type VertexKeyType string

const (
	VertexKeyTypeJSON   VertexKeyType = "json"
	VertexKeyTypeAPIKey VertexKeyType = "api_key"
)

type AwsKeyType string

const (
	AwsKeyTypeAKSK   AwsKeyType = "ak_sk" // 默认
	AwsKeyTypeApiKey AwsKeyType = "api_key"
)

type AwsApiType string

const (
	AwsApiTypeInvokeModel AwsApiType = "invoke_model"
	AwsApiTypeMantle      AwsApiType = "mantle"
)

type ChannelOtherSettings struct {
	AzureResponsesVersion                 string                `json:"azure_responses_version,omitempty"`
	VertexKeyType                         VertexKeyType         `json:"vertex_key_type,omitempty"`    // "json" or "api_key"
	VertexProjectID                       string                `json:"vertex_project_id,omitempty"`  // 仅当 vertex_key_type=api_key 时使用；JSON 模式下从 service account 解析
	VertexAPIVersion                      string                `json:"vertex_api_version,omitempty"` // Google 模型（Gemini、Imagen）请求路径版本："v1"（默认）或 "v1beta1"
	OpenRouterEnterprise                  *bool                 `json:"openrouter_enterprise,omitempty"`
	ClaudeBetaQuery                       bool                  `json:"claude_beta_query,omitempty"`          // Claude 渠道是否强制追加 ?beta=true
	AllowServiceTier                      bool                  `json:"allow_service_tier,omitempty"`         // 是否允许 service_tier 透传（默认过滤以避免额外计费）
	AllowInferenceGeo                     bool                  `json:"allow_inference_geo,omitempty"`        // 是否允许 inference_geo 透传（仅 Claude，默认过滤以满足数据驻留合规
	AllowSpeed                            bool                  `json:"allow_speed,omitempty"`                // 是否允许 speed 透传（仅 Claude，默认过滤以避免意外切换推理速度模式）
	AllowSafetyIdentifier                 bool                  `json:"allow_safety_identifier,omitempty"`    // 是否允许 safety_identifier 透传（默认过滤以保护用户隐私）
	DisableStore                          bool                  `json:"disable_store,omitempty"`              // 是否禁用 store 透传（默认允许透传，禁用后可能导致 Codex 无法使用）
	AllowIncludeObfuscation               bool                  `json:"allow_include_obfuscation,omitempty"`  // 是否允许 stream_options.include_obfuscation 透传（默认过滤以避免关闭流混淆保护）
	DisableTaskPollingSleep               bool                  `json:"disable_task_polling_sleep,omitempty"` // 是否跳过异步任务轮询间隔
	AwsKeyType                            AwsKeyType            `json:"aws_key_type,omitempty"`
	AwsApiType                            AwsApiType            `json:"aws_api_type,omitempty"`
	UpstreamModelUpdateCheckEnabled       bool                  `json:"upstream_model_update_check_enabled,omitempty"`        // 是否检测上游模型更新
	UpstreamModelUpdateAutoSyncEnabled    bool                  `json:"upstream_model_update_auto_sync_enabled,omitempty"`    // 是否自动同步上游模型更新
	UpstreamModelUpdateLastCheckTime      int64                 `json:"upstream_model_update_last_check_time,omitempty"`      // 上次检测时间
	UpstreamModelUpdateLastDetectedModels []string              `json:"upstream_model_update_last_detected_models,omitempty"` // 上次检测到的可加入模型
	UpstreamModelUpdateLastRemovedModels  []string              `json:"upstream_model_update_last_removed_models,omitempty"`  // 上次检测到的可删除模型
	UpstreamModelUpdateIgnoredModels      []string              `json:"upstream_model_update_ignored_models,omitempty"`       // 手动忽略的模型
	AdvancedCustom                        *AdvancedCustomConfig `json:"advanced_custom,omitempty"`
	// OllamaOpenAIChat routes Ollama chat completions to the OpenAI-compatible
	// /v1/chat/completions endpoint. When unset, chat completions keep using
	// the native /api/chat protocol.
	OllamaOpenAIChat bool `json:"ollama_openai_chat,omitempty"`
	// ToolLossPolicy is a channel-level opt-in for request-phase conversion
	// rejection. Empty follows the default allow policy. Accepted values:
	// "", "allow", "safe", "strict".
	ToolLossPolicy string `json:"tool_loss_policy,omitempty"`
	// PluginConfig is the config a type-61 channel gives its plugin, checked
	// against the plugin's meta.channelConfig when the channel is saved.
	PluginConfig json.RawMessage `json:"plugin_config,omitempty"`
	// PluginRoutes switches relay routes of a type-61 channel's plugin on or
	// off, keyed by route (see pluginkit.RelayRouteKey). Only entries that
	// differ from the route's default are kept.
	PluginRoutes map[string]bool `json:"plugin_routes,omitempty"`
	// NovelAIPresetsDisabled turns the NovelAI web client's prompt presets
	// (quality tags and the UC preset) off by default for OpenAI-format
	// requests on a NovelAI channel; a request can still ask for them with
	// qualityToggle, qualityPresetId or ucPresetId.
	NovelAIPresetsDisabled bool `json:"novelai_presets_disabled,omitempty"`
	// NovelAIHDDisabled turns off the HD pass (a 1.5× img2img enhance of each
	// text-to-image result, which costs the account Anlas and the user the
	// NovelAI price table's HD price) for OpenAI-format requests on a NovelAI
	// channel. HD runs only for a request that asks for it ("hd": true, or
	// the images quality "hd" or "high" without "hd"), and never while this
	// is on.
	NovelAIHDDisabled bool `json:"novelai_hd_disabled,omitempty"`
	// NovelAIUpscaleEnabled turns on NovelAI's 2x upscale (/ai/upscale) of
	// each image of a NovelAI channel's OpenAI-format generations, after the
	// base pass and HD, at the same user price. A request can skip it with
	// "upscale": false, never ask for it where the channel has it off.
	NovelAIUpscaleEnabled bool `json:"novelai_upscale_enabled,omitempty"`
	// NovelAIFreeFallback makes a NovelAI channel whose account is out of
	// Anlas (a 402, or a balance read below the request's Anlas) generate in
	// a way that spends none instead of failing: the request goes on the same
	// key within NovelAI Opus's free limits (at most 1 MP and 28 steps, one
	// image a call, no HD or upscale). A request that has no such form (a V5
	// model without its free allowance, Precise Reference, more than four
	// vibes, or one already within the limits) fails with the channel's
	// NovelAINoAnlasMessage. Off (unset) sends every request as asked, and a
	// 402 fails with that message too.
	NovelAIFreeFallback bool `json:"novelai_free_fallback,omitempty"`
	// NovelAINoAnlasMessage is the error a NovelAI channel answers when its
	// account is out of Anlas and the request cannot be generated without
	// them; blank means the built-in translated message. It is the
	// operator's own text, returned as written (trimmed, at most
	// NovelAINoAnlasMessageMaxRunes).
	NovelAINoAnlasMessage string `json:"novelai_no_anlas_message,omitempty"`
	// NovelAIQueueLimit is how many requests may wait for each busy key of a
	// NovelAI channel on NovelAI's host, the generating one aside; nil means
	// NovelAIQueueLimitDefault, 0 no waiting.
	NovelAIQueueLimit *int `json:"novelai_queue_limit,omitempty"`
	// MiniMaxVoiceMapping maps the voice names a client may send in an
	// OpenAI-format speech request on a MiniMax channel (such as alloy) to
	// MiniMax voice IDs. Names match ignoring case and surrounding spaces;
	// the key "default" is the voice of a request that names none. Entries
	// add to or override the host's built-in table for OpenAI's voices and
	// never disable it; a name in neither is sent to MiniMax as written.
	// Stored as the operator typed it.
	MiniMaxVoiceMapping map[string]string `json:"minimax_voice_mapping,omitempty"`
	// UpstreamQuotaErrorMaskEnabled replaces the error an upstream answers
	// when its own account is out of balance or quota with the channel's
	// message and status before it reaches the user. Off (unset) passes the
	// upstream error through as it is. Zero values of the three fields all
	// mean the default, so they need no pointers.
	UpstreamQuotaErrorMaskEnabled bool `json:"upstream_quota_error_mask_enabled,omitempty"`
	// UpstreamQuotaErrorMessage is that message; blank means
	// UpstreamQuotaErrorMessageDefault.
	UpstreamQuotaErrorMessage string `json:"upstream_quota_error_message,omitempty"`
	// UpstreamQuotaErrorStatusCode is that status; 0 means
	// UpstreamQuotaErrorStatusCodeDefault.
	UpstreamQuotaErrorStatusCode int `json:"upstream_quota_error_status_code,omitempty"`
	// GeminiThinkingSuffixEnabled lets a Gemini channel read thinking suffixes
	// on model names (-128, -low … -max, -nothinking; see
	// reasoning.ParseGeminiChannelThinkingSuffix) and think at high with
	// thoughts returned when a name has none. Off by default.
	GeminiThinkingSuffixEnabled bool `json:"gemini_thinking_suffix_enabled,omitempty"`
	// GeminiFreeKeyEnabled turns on free key mode on a Gemini (AI Studio)
	// channel: each key's requests are limited per model to the free tier's
	// requests per minute, input tokens per minute and requests per Pacific
	// day, and a request goes to a key with room for it. Off (unset) relays
	// as before.
	GeminiFreeKeyEnabled bool `json:"gemini_free_key_enabled,omitempty"`
	// GeminiFreeKeyRevealTierErrors passes Google's free tier errors to the
	// user as Google sent them; off (unset) answers them as a plain rate limit.
	GeminiFreeKeyRevealTierErrors bool `json:"gemini_free_key_reveal_tier_errors,omitempty"`
	// GeminiFreeKeyTokenCounter is how a request's input tokens are counted:
	// GeminiFreeKeyTokenCounterCountTokens (blank, the default) or
	// GeminiFreeKeyTokenCounterLocal.
	GeminiFreeKeyTokenCounter string `json:"gemini_free_key_token_counter,omitempty"`
	// GeminiFreeKeyMaxAttempts is how many keys one request may try on the
	// channel; 0 means GeminiFreeKeyMaxAttemptsDefault.
	GeminiFreeKeyMaxAttempts int `json:"gemini_free_key_max_attempts,omitempty"`
	// GeminiFreeKeyModelLimits are the free tier's limits per model; nil
	// (or empty, which is not stored) means DefaultGeminiFreeKeyModelLimits.
	GeminiFreeKeyModelLimits []GeminiFreeKeyModelLimit `json:"gemini_free_key_model_limits,omitempty"`
	// ModerationEnabled checks every request on an OpenAI channel before it
	// is sent upstream: the channel's rules first, then OpenAI's moderation
	// model with the channel's own key. Off (unset) relays as before.
	ModerationEnabled bool `json:"moderation_enabled,omitempty"`
	// ModerationFailOpen sends a request upstream unchecked when the
	// moderation call fails; off (unset) rejects it.
	ModerationFailOpen bool `json:"moderation_fail_open,omitempty"`
	// ModerationCategories are the categories (ModerationCategoryNames) whose
	// flag rejects a request; empty lets OpenAI's flagged verdict decide.
	ModerationCategories []string `json:"moderation_categories,omitempty"`
	// ModerationSkipImages leaves a request's images unchecked.
	ModerationSkipImages bool `json:"moderation_skip_images,omitempty"`
	// ModerationMaxChars is how many characters of not yet checked text one
	// attempt may send to OpenAI; 0 means ModerationMaxCharsDefault.
	ModerationMaxChars int `json:"moderation_max_chars,omitempty"`
	// ModerationTimeoutSeconds is one time limit for all moderation calls of
	// an attempt; 0 means ModerationTimeoutSecondsDefault.
	ModerationTimeoutSeconds int `json:"moderation_timeout_seconds,omitempty"`
	// ModerationRulePresets lists the built-in rules (ModerationRulePresets)
	// the channel runs. It is a pointer so that a list the admin emptied
	// stays an explicit [] when the settings are re-marshalled; nil means it
	// was never set. Nil and empty both run no preset.
	ModerationRulePresets *[]string `json:"moderation_rule_presets,omitempty"`
	// ModerationRules are the channel's own keyword and regex rules.
	ModerationRules []ModerationRule `json:"moderation_rules,omitempty"`
	// SendSafetyIdentifier sets safety_identifier on the Chat Completions and
	// Responses bodies an OpenAI channel sends upstream to a stable hashed
	// value of the user, replacing the client's value. Independent of
	// ModerationEnabled.
	SendSafetyIdentifier bool `json:"send_safety_identifier,omitempty"`
}

const (
	// UpstreamQuotaErrorMessageDefault is the message an upstream balance
	// error is replaced with when the channel sets none. It is the operator's
	// own response text, so it is not translated.
	UpstreamQuotaErrorMessageDefault = "上游tokens数量不足"
	// UpstreamQuotaErrorMessageMaxRunes bounds the channel's message.
	UpstreamQuotaErrorMessageMaxRunes = 500
	// UpstreamQuotaErrorStatusCodeDefault is the status an upstream balance
	// error is replaced with when the channel sets none.
	UpstreamQuotaErrorStatusCodeDefault = 403
	// UpstreamQuotaErrorStatusCodeMin and UpstreamQuotaErrorStatusCodeMax
	// bound the channel's status to client and server errors.
	UpstreamQuotaErrorStatusCodeMin = 400
	UpstreamQuotaErrorStatusCodeMax = 599
)

// EffectiveUpstreamQuotaErrorMessage is the message that replaces an upstream
// balance error: the channel's own, trimmed and at most
// UpstreamQuotaErrorMessageMaxRunes long, or the default when blank.
func (s *ChannelOtherSettings) EffectiveUpstreamQuotaErrorMessage() string {
	if s == nil {
		return UpstreamQuotaErrorMessageDefault
	}
	message := strings.TrimSpace(s.UpstreamQuotaErrorMessage)
	if message == "" {
		return UpstreamQuotaErrorMessageDefault
	}
	if runes := []rune(message); len(runes) > UpstreamQuotaErrorMessageMaxRunes {
		return string(runes[:UpstreamQuotaErrorMessageMaxRunes])
	}
	return message
}

// EffectiveUpstreamQuotaErrorStatusCode is the status that replaces an
// upstream balance error: the channel's own, or the default when unset or
// outside UpstreamQuotaErrorStatusCodeMin to UpstreamQuotaErrorStatusCodeMax.
func (s *ChannelOtherSettings) EffectiveUpstreamQuotaErrorStatusCode() int {
	if s == nil || s.UpstreamQuotaErrorStatusCode < UpstreamQuotaErrorStatusCodeMin || s.UpstreamQuotaErrorStatusCode > UpstreamQuotaErrorStatusCodeMax {
		return UpstreamQuotaErrorStatusCodeDefault
	}
	return s.UpstreamQuotaErrorStatusCode
}

// ValidateUpstreamQuotaError rejects a message longer than
// UpstreamQuotaErrorMessageMaxRunes once trimmed, and a status other than 0
// (the default) or UpstreamQuotaErrorStatusCodeMin to
// UpstreamQuotaErrorStatusCodeMax.
func (s *ChannelOtherSettings) ValidateUpstreamQuotaError() error {
	if s == nil {
		return nil
	}
	if utf8.RuneCountInString(strings.TrimSpace(s.UpstreamQuotaErrorMessage)) > UpstreamQuotaErrorMessageMaxRunes {
		return fmt.Errorf("upstream_quota_error_message must be at most %d characters", UpstreamQuotaErrorMessageMaxRunes)
	}
	if code := s.UpstreamQuotaErrorStatusCode; code != 0 && (code < UpstreamQuotaErrorStatusCodeMin || code > UpstreamQuotaErrorStatusCodeMax) {
		return fmt.Errorf("upstream_quota_error_status_code must be between %d and %d", UpstreamQuotaErrorStatusCodeMin, UpstreamQuotaErrorStatusCodeMax)
	}
	return nil
}

// NovelAINoAnlasMessageMaxRunes bounds a NovelAI channel's message for an
// account out of Anlas.
const NovelAINoAnlasMessageMaxRunes = 500

// EffectiveNovelAINoAnlasMessage is the channel's message for an account out
// of Anlas, trimmed and at most NovelAINoAnlasMessageMaxRunes long; "" when
// it sets none, and the built-in message applies.
func (s *ChannelOtherSettings) EffectiveNovelAINoAnlasMessage() string {
	if s == nil {
		return ""
	}
	message := strings.TrimSpace(s.NovelAINoAnlasMessage)
	if runes := []rune(message); len(runes) > NovelAINoAnlasMessageMaxRunes {
		return string(runes[:NovelAINoAnlasMessageMaxRunes])
	}
	return message
}

// ValidateNovelAINoAnlasMessage rejects a message longer than
// NovelAINoAnlasMessageMaxRunes once trimmed.
func (s *ChannelOtherSettings) ValidateNovelAINoAnlasMessage() error {
	if s == nil {
		return nil
	}
	if utf8.RuneCountInString(strings.TrimSpace(s.NovelAINoAnlasMessage)) > NovelAINoAnlasMessageMaxRunes {
		return fmt.Errorf("novelai_no_anlas_message must be at most %d characters", NovelAINoAnlasMessageMaxRunes)
	}
	return nil
}

const (
	// NovelAIQueueLimitDefault is the queue limit per key of a NovelAI
	// channel that sets none.
	NovelAIQueueLimitDefault = 10
	// NovelAIQueueLimitMax bounds the queue limit per key: a waiter further
	// back than this would wait longer than a generation's longest wait.
	NovelAIQueueLimitMax = 100
)

// EffectiveNovelAIQueueLimit is the queue limit per key a NovelAI channel
// uses: the default when unset or negative, at most NovelAIQueueLimitMax.
func (s *ChannelOtherSettings) EffectiveNovelAIQueueLimit() int {
	if s == nil || s.NovelAIQueueLimit == nil || *s.NovelAIQueueLimit < 0 {
		return NovelAIQueueLimitDefault
	}
	return min(*s.NovelAIQueueLimit, NovelAIQueueLimitMax)
}

// ValidateNovelAIQueueLimit rejects a queue limit per key outside 0 to
// NovelAIQueueLimitMax; unset keeps the default.
func (s *ChannelOtherSettings) ValidateNovelAIQueueLimit() error {
	if s == nil || s.NovelAIQueueLimit == nil {
		return nil
	}
	if limit := *s.NovelAIQueueLimit; limit < 0 || limit > NovelAIQueueLimitMax {
		return fmt.Errorf("novelai_queue_limit must be between 0 and %d", NovelAIQueueLimitMax)
	}
	return nil
}

const (
	// MiniMaxVoiceMappingMaxEntries bounds the entries of a MiniMax
	// channel's voice mapping.
	MiniMaxVoiceMappingMaxEntries = 64
	// MiniMaxVoiceMappingNameMaxRunes bounds a voice name once trimmed.
	MiniMaxVoiceMappingNameMaxRunes = 64
	// MiniMaxVoiceMappingVoiceIDMaxRunes bounds a MiniMax voice ID once
	// trimmed (MiniMax's own limit for the IDs of cloned voices).
	MiniMaxVoiceMappingVoiceIDMaxRunes = 256
)

// ValidateMiniMaxVoiceMapping rejects a voice mapping of more than
// MiniMaxVoiceMappingMaxEntries entries, a voice name that is blank or longer
// than MiniMaxVoiceMappingNameMaxRunes once trimmed, a voice ID that is
// blank or longer than MiniMaxVoiceMappingVoiceIDMaxRunes once trimmed, and
// two names that are the same once trimmed and lower-cased.
func (s *ChannelOtherSettings) ValidateMiniMaxVoiceMapping() error {
	if s == nil {
		return nil
	}
	if len(s.MiniMaxVoiceMapping) > MiniMaxVoiceMappingMaxEntries {
		return fmt.Errorf("minimax_voice_mapping must have at most %d entries", MiniMaxVoiceMappingMaxEntries)
	}
	// Sorted, so that a mapping with several problems is refused for the
	// same one every time.
	seen := make(map[string]string, len(s.MiniMaxVoiceMapping))
	for _, name := range slices.Sorted(maps.Keys(s.MiniMaxVoiceMapping)) {
		trimmed := strings.TrimSpace(name)
		if trimmed == "" {
			return fmt.Errorf("minimax_voice_mapping must not have a blank voice name")
		}
		if utf8.RuneCountInString(trimmed) > MiniMaxVoiceMappingNameMaxRunes {
			return fmt.Errorf("minimax_voice_mapping voice name %q must be at most %d characters", trimmed, MiniMaxVoiceMappingNameMaxRunes)
		}
		voiceID := strings.TrimSpace(s.MiniMaxVoiceMapping[name])
		if voiceID == "" {
			return fmt.Errorf("minimax_voice_mapping[%q] must not be blank", trimmed)
		}
		if utf8.RuneCountInString(voiceID) > MiniMaxVoiceMappingVoiceIDMaxRunes {
			return fmt.Errorf("minimax_voice_mapping[%q] must be at most %d characters", trimmed, MiniMaxVoiceMappingVoiceIDMaxRunes)
		}
		folded := strings.ToLower(trimmed)
		if other, ok := seen[folded]; ok {
			return fmt.Errorf("minimax_voice_mapping has both %q and %q, which are the same voice name", other, trimmed)
		}
		seen[folded] = trimmed
	}
	return nil
}

func (s *ChannelOtherSettings) IsOpenRouterEnterprise() bool {
	if s == nil || s.OpenRouterEnterprise == nil {
		return false
	}
	return *s.OpenRouterEnterprise
}

// ValidateToolLossPolicy validates the channel-level request-phase tool-loss
// policy. Empty keeps the default allow policy.
func (s *ChannelOtherSettings) ValidateToolLossPolicy() error {
	if s == nil {
		return nil
	}
	switch strings.TrimSpace(s.ToolLossPolicy) {
	case "", string(types.ConversionLossPolicyAllow), string(types.ConversionLossPolicySafe), string(types.ConversionLossPolicyStrict):
		return nil
	default:
		return fmt.Errorf("invalid tool_loss_policy: %s", s.ToolLossPolicy)
	}
}

const (
	AdvancedCustomConverterSGLangRerank                = "jina_rerank_to_sglang"
	advancedCustomConverterNone                        = "none"
	advancedCustomConverterClaudeMessagesToOpenAIChat  = "anthropic_messages_to_openai_chat_completions"
	advancedCustomConverterOpenAIChatToClaudeMessages  = "openai_chat_completions_to_anthropic_messages"
	advancedCustomConverterOpenAIChatToOpenAIResponses = "openai_chat_completions_to_openai_responses"
	advancedCustomConverterOpenAIResponsesToOpenAIChat = "openai_responses_to_openai_chat_completions"
	advancedCustomConverterOpenAIResponsesToGemini     = "openai_responses_to_gemini_generate_content"
	advancedCustomConverterGeminiContentToOpenAIChat   = "gemini_generate_content_to_openai_chat_completions"
	advancedCustomConverterOpenAIChatToGeminiContent   = "openai_chat_completions_to_gemini_generate_content"
	// Same values as relayconvert.ConverterClaudeMessagesToOpenAIResponses,
	// relayconvert.ConverterGeminiContentToOpenAIResponses and
	// relayconvert.ConverterOpenAIResponsesToClaudeMessages.
	advancedCustomConverterClaudeMessagesToOpenAIResponses = "claude_messages_to_openai_responses"
	advancedCustomConverterGeminiContentToOpenAIResponses  = "gemini_generate_content_to_openai_responses"
	advancedCustomConverterOpenAIResponsesToClaudeMessages = "openai_responses_to_claude_messages"
)

const (
	AdvancedCustomAuthTypeNone   = "none"
	AdvancedCustomAuthTypeHeader = "header"
	AdvancedCustomAuthTypeQuery  = "query"
)

type AdvancedCustomConfig struct {
	Routes []AdvancedCustomRoute `json:"advanced_routes,omitempty"`
}

type AdvancedCustomRoute struct {
	IncomingPath           string                   `json:"incoming_path,omitempty"`
	UpstreamPath           string                   `json:"upstream_path,omitempty"`
	Converter              string                   `json:"converter,omitempty"`
	Models                 []string                 `json:"models,omitempty"`
	Auth                   *AdvancedCustomRouteAuth `json:"auth,omitempty"`
	PassThroughBodyEnabled bool                     `json:"pass_through_body_enabled,omitempty"`
}

// SupportsPassThroughBody reports whether the route converter leaves the request body untouched.
func (r AdvancedCustomRoute) SupportsPassThroughBody() bool {
	switch strings.TrimSpace(r.Converter) {
	case "", advancedCustomConverterNone, AdvancedCustomConverterSGLangRerank:
		return true
	default:
		return false
	}
}

type AdvancedCustomRouteAuth struct {
	Type  string `json:"type,omitempty"`
	Name  string `json:"name,omitempty"`
	Value string `json:"value,omitempty"`
}

const (
	advancedCustomModelPlaceholder = "{model}"
	advancedCustomModelRegexPrefix = "re:"
)

const (
	advancedCustomEndpointPathOpenAIChat             = "/v1/chat/completions"
	advancedCustomEndpointPathOpenAIResponses        = "/v1/responses"
	advancedCustomEndpointPathOpenAIResponsesCompact = "/v1/responses/compact"
	advancedCustomEndpointPathOpenAIAlphaSearch      = "/v1/alpha/search"
	advancedCustomEndpointPathDeepSeekToolsSearch    = "/v1/tools/search"
	advancedCustomEndpointPathDeepSeekToolsFetch     = "/v1/tools/fetch"
	advancedCustomEndpointPathClaudeMessages         = "/v1/messages"
	advancedCustomEndpointPathJinaRerank             = "/v1/rerank"
	advancedCustomEndpointPathImageGeneration        = "/v1/images/generations"
	advancedCustomEndpointPathEmbeddings             = "/v1/embeddings"
)

const (
	// AdvancedCustomModelListPath identifies the optional OpenAI Models discovery route.
	AdvancedCustomModelListPath = "/v1/models"
	// AdvancedCustomBalancePath identifies the optional balance lookup route used by channel management.
	AdvancedCustomBalancePath = "/v1/dashboard/billing/credit_grants"
)

// AcceptsModel reports whether the route's Models list admits model, as
// MatchPathForModel matches it; an empty list admits every model.
func (r AdvancedCustomRoute) AcceptsModel(model string) bool {
	return matchAdvancedCustomRouteModel(r.Models, strings.TrimSpace(model))
}

// IsNative reports whether the route forwards requests without protocol
// conversion. Validate normalizes an empty converter to none, but callers may
// see configurations that were never saved.
func (r AdvancedCustomRoute) IsNative() bool {
	converter := strings.TrimSpace(r.Converter)
	return converter == "" || converter == advancedCustomConverterNone
}

// MatchPath returns the first route whose IncomingPath matches requestPath.
// Matching mirrors the relay adaptor: exact match, {model} placeholder, and
// :generateContent <-> :streamGenerateContent equivalence.
func (c *AdvancedCustomConfig) MatchPath(requestPath string) (AdvancedCustomRoute, bool) {
	if c == nil {
		return AdvancedCustomRoute{}, false
	}
	for _, route := range c.Routes {
		if matchAdvancedCustomIncomingPath(strings.TrimSpace(route.IncomingPath), requestPath) {
			return route, true
		}
	}
	return AdvancedCustomRoute{}, false
}

// MatchPathForModel returns the first route whose IncomingPath and Models match.
// An empty Models list is a catch-all fallback for that incoming path.
func (c *AdvancedCustomConfig) MatchPathForModel(requestPath string, model string) (AdvancedCustomRoute, bool) {
	if c == nil {
		return AdvancedCustomRoute{}, false
	}
	model = strings.TrimSpace(model)
	for _, route := range c.Routes {
		if matchAdvancedCustomIncomingPath(strings.TrimSpace(route.IncomingPath), requestPath) &&
			matchAdvancedCustomRouteModel(route.Models, model) {
			return route, true
		}
	}
	return AdvancedCustomRoute{}, false
}

// ModelListRoute returns the explicitly configured OpenAI Models discovery route.
// Template routes that merely happen to match /v1/models are not discovery routes.
func (c *AdvancedCustomConfig) ModelListRoute() (AdvancedCustomRoute, bool) {
	if c == nil {
		return AdvancedCustomRoute{}, false
	}
	for _, route := range c.Routes {
		if strings.TrimSpace(route.IncomingPath) == AdvancedCustomModelListPath {
			return route, true
		}
	}
	return AdvancedCustomRoute{}, false
}

// BalanceRoute returns the explicitly configured channel-management balance route.
func (c *AdvancedCustomConfig) BalanceRoute() (AdvancedCustomRoute, bool) {
	if c == nil {
		return AdvancedCustomRoute{}, false
	}
	for _, route := range c.Routes {
		if strings.TrimSpace(route.IncomingPath) == AdvancedCustomBalancePath {
			return route, true
		}
	}
	return AdvancedCustomRoute{}, false
}

// SupportsPath reports whether any route matches requestPath.
func (c *AdvancedCustomConfig) SupportsPath(requestPath string) bool {
	_, ok := c.MatchPath(requestPath)
	return ok
}

// SupportsPathForModel reports whether any route matches requestPath and model.
func (c *AdvancedCustomConfig) SupportsPathForModel(requestPath string, model string) bool {
	_, ok := c.MatchPathForModel(requestPath, model)
	return ok
}

func (c *AdvancedCustomConfig) SupportedEndpointTypesForModel(model string) []types.EndpointType {
	if c == nil {
		return nil
	}
	model = strings.TrimSpace(model)
	endpoints := make([]types.EndpointType, 0, len(c.Routes))
	seen := make(map[types.EndpointType]struct{}, len(c.Routes))
	for _, route := range c.Routes {
		if !matchAdvancedCustomRouteModel(route.Models, model) {
			continue
		}
		endpointType, ok := advancedCustomEndpointTypeFromIncomingPath(strings.TrimSpace(route.IncomingPath))
		if !ok {
			continue
		}
		if _, exists := seen[endpointType]; exists {
			continue
		}
		seen[endpointType] = struct{}{}
		endpoints = append(endpoints, endpointType)
	}
	return endpoints
}

func advancedCustomEndpointTypeFromIncomingPath(incomingPath string) (types.EndpointType, bool) {
	switch incomingPath {
	case advancedCustomEndpointPathOpenAIChat:
		return types.EndpointTypeOpenAI, true
	case advancedCustomEndpointPathOpenAIResponses:
		return types.EndpointTypeOpenAIResponse, true
	case advancedCustomEndpointPathOpenAIResponsesCompact:
		return types.EndpointTypeOpenAIResponseCompact, true
	case advancedCustomEndpointPathOpenAIAlphaSearch:
		return types.EndpointTypeOpenAIAlphaSearch, true
	case advancedCustomEndpointPathDeepSeekToolsSearch:
		return types.EndpointTypeDeepSeekToolsSearch, true
	case advancedCustomEndpointPathDeepSeekToolsFetch:
		return types.EndpointTypeDeepSeekToolsFetch, true
	case advancedCustomEndpointPathClaudeMessages:
		return types.EndpointTypeAnthropic, true
	case advancedCustomEndpointPathJinaRerank:
		return types.EndpointTypeJinaRerank, true
	case advancedCustomEndpointPathImageGeneration:
		return types.EndpointTypeImageGeneration, true
	case advancedCustomEndpointPathEmbeddings:
		return types.EndpointTypeEmbeddings, true
	default:
		if isAdvancedCustomGeminiIncomingPath(incomingPath) {
			return types.EndpointTypeGemini, true
		}
		return "", false
	}
}

func isAdvancedCustomGeminiIncomingPath(incomingPath string) bool {
	if !strings.HasPrefix(incomingPath, "/v1beta/models/") {
		return false
	}
	return strings.Contains(incomingPath, ":generateContent") || strings.Contains(incomingPath, ":streamGenerateContent")
}

func matchAdvancedCustomRouteModel(models []string, model string) bool {
	normalizedModels := normalizeAdvancedCustomRouteModels(models)
	if len(normalizedModels) == 0 {
		return true
	}
	for _, allowedModel := range normalizedModels {
		if matchAdvancedCustomRouteModelRule(allowedModel, model) {
			return true
		}
	}
	return false
}

// advancedCustomModelRegexCache caches compiled route model patterns. Route model
// matching runs on the request hot path (distributor affinity, ability filtering,
// channel cache filtering, adaptor resolve), so patterns must not be recompiled per
// request. Invalid patterns are cached as nil to avoid recompiling them as well.
var advancedCustomModelRegexCache sync.Map // pattern string -> *regexp.Regexp (nil when invalid)

func compileAdvancedCustomModelRegex(pattern string) *regexp.Regexp {
	if cached, ok := advancedCustomModelRegexCache.Load(pattern); ok {
		re, _ := cached.(*regexp.Regexp)
		return re
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		re = nil
	}
	advancedCustomModelRegexCache.Store(pattern, re)
	return re
}

func matchAdvancedCustomRouteModelRule(rule string, model string) bool {
	if !strings.HasPrefix(rule, advancedCustomModelRegexPrefix) {
		return rule == model
	}
	pattern := strings.TrimPrefix(rule, advancedCustomModelRegexPrefix)
	if pattern == "" {
		return false
	}
	re := compileAdvancedCustomModelRegex(pattern)
	return re != nil && re.MatchString(model)
}

func matchAdvancedCustomIncomingPath(configuredPath string, requestPath string) bool {
	if matchAdvancedCustomIncomingPathTemplate(configuredPath, requestPath) {
		return true
	}
	if strings.Contains(configuredPath, ":generateContent") {
		streamPath := strings.Replace(configuredPath, ":generateContent", ":streamGenerateContent", 1)
		return matchAdvancedCustomIncomingPathTemplate(streamPath, requestPath)
	}
	return false
}

func matchAdvancedCustomIncomingPathTemplate(configuredPath string, requestPath string) bool {
	if !strings.Contains(configuredPath, advancedCustomModelPlaceholder) {
		return configuredPath == requestPath
	}

	parts := strings.Split(configuredPath, advancedCustomModelPlaceholder)
	if len(parts) != 2 {
		return false
	}
	if !strings.HasPrefix(requestPath, parts[0]) || !strings.HasSuffix(requestPath, parts[1]) {
		return false
	}

	model := strings.TrimSuffix(strings.TrimPrefix(requestPath, parts[0]), parts[1])
	return model != "" && !strings.Contains(model, "/")
}

func IsAdvancedCustomConverterAllowed(converter string) bool {
	switch converter {
	case advancedCustomConverterNone,
		AdvancedCustomConverterSGLangRerank,
		advancedCustomConverterClaudeMessagesToOpenAIChat,
		advancedCustomConverterOpenAIChatToClaudeMessages,
		advancedCustomConverterOpenAIChatToOpenAIResponses,
		advancedCustomConverterOpenAIResponsesToOpenAIChat,
		advancedCustomConverterOpenAIResponsesToGemini,
		advancedCustomConverterOpenAIResponsesToClaudeMessages,
		advancedCustomConverterGeminiContentToOpenAIChat,
		advancedCustomConverterOpenAIChatToGeminiContent,
		advancedCustomConverterClaudeMessagesToOpenAIResponses,
		advancedCustomConverterGeminiContentToOpenAIResponses:
		return true
	default:
		return false
	}
}

func (c *AdvancedCustomConfig) Validate() error {
	if c == nil {
		return fmt.Errorf("advanced_custom is required")
	}
	if len(c.Routes) == 0 {
		return fmt.Errorf("advanced_custom requires at least one route")
	}

	paths := make(map[string]*advancedCustomPathModelState, len(c.Routes))
	modelListRouteIndex := -1
	balanceRouteIndex := -1
	for i := range c.Routes {
		route := c.Routes[i]
		route.IncomingPath = strings.TrimSpace(route.IncomingPath)
		upstreamPath := strings.TrimSpace(route.UpstreamPath)
		route.Converter = strings.TrimSpace(route.Converter)
		if route.Converter == "" {
			route.Converter = advancedCustomConverterNone
		}

		if route.IncomingPath == "" {
			return fmt.Errorf("advanced_custom.advanced_routes[%d].incoming_path is required", i)
		}
		if !strings.HasPrefix(route.IncomingPath, "/") {
			return fmt.Errorf("advanced_custom.advanced_routes[%d].incoming_path must start with /", i)
		}
		if strings.Contains(route.IncomingPath, "?") {
			return fmt.Errorf("advanced_custom.advanced_routes[%d].incoming_path must not include query", i)
		}
		if route.IncomingPath == AdvancedCustomModelListPath || route.IncomingPath == AdvancedCustomBalancePath {
			managementRouteName := route.IncomingPath
			previousIndex := modelListRouteIndex
			if route.IncomingPath == AdvancedCustomBalancePath {
				previousIndex = balanceRouteIndex
			}
			if previousIndex >= 0 {
				return fmt.Errorf("advanced_custom.advanced_routes[%d] duplicates the %s route at advanced_routes[%d]", i, managementRouteName, previousIndex)
			}
			if route.IncomingPath == AdvancedCustomModelListPath {
				modelListRouteIndex = i
			} else {
				balanceRouteIndex = i
			}
			if len(normalizeAdvancedCustomRouteModels(route.Models)) > 0 {
				return fmt.Errorf("advanced_custom.advanced_routes[%d].models must be empty for %s", i, managementRouteName)
			}
			if route.Converter != advancedCustomConverterNone {
				return fmt.Errorf("advanced_custom.advanced_routes[%d].converter must be none for %s", i, managementRouteName)
			}
			if strings.Contains(upstreamPath, advancedCustomModelPlaceholder) {
				return fmt.Errorf("advanced_custom.advanced_routes[%d].upstream_path must not contain %s for %s", i, advancedCustomModelPlaceholder, managementRouteName)
			}
			if route.PassThroughBodyEnabled {
				return fmt.Errorf("advanced_custom.advanced_routes[%d].pass_through_body_enabled must be false for %s", i, managementRouteName)
			}
		}
		if err := validateAdvancedCustomRouteModels(i, route.IncomingPath, route.Models, paths); err != nil {
			return err
		}

		if upstreamPath == "" {
			return fmt.Errorf("advanced_custom.advanced_routes[%d].upstream_path is required", i)
		}
		if err := validateAdvancedCustomUpstreamTarget(i, upstreamPath); err != nil {
			return err
		}

		if !IsAdvancedCustomConverterAllowed(route.Converter) {
			return fmt.Errorf("advanced_custom.advanced_routes[%d].converter is not registered: %s", i, route.Converter)
		}
		if err := validateAdvancedCustomConverterPath(i, route.IncomingPath, route.Converter); err != nil {
			return err
		}
		if route.PassThroughBodyEnabled && !route.SupportsPassThroughBody() {
			return fmt.Errorf("advanced_custom.advanced_routes[%d].pass_through_body_enabled requires converter none: %s", i, route.Converter)
		}
		if err := validateAdvancedCustomRouteAuth(i, route.Auth); err != nil {
			return err
		}
	}

	return nil
}

type advancedCustomPathModelState struct {
	catchAllIndex int
	modelIndexes  map[string]int
}

func validateAdvancedCustomRouteModels(index int, incomingPath string, models []string, paths map[string]*advancedCustomPathModelState) error {
	state := paths[incomingPath]
	if state == nil {
		state = &advancedCustomPathModelState{
			catchAllIndex: -1,
			modelIndexes:  make(map[string]int),
		}
		paths[incomingPath] = state
	}

	normalizedModels := normalizeAdvancedCustomRouteModels(models)
	if len(normalizedModels) == 0 {
		if state.catchAllIndex >= 0 {
			return fmt.Errorf("advanced_custom.advanced_routes[%d].models catch-all already exists for incoming_path: %s", index, incomingPath)
		}
		state.catchAllIndex = index
		return nil
	}

	if state.catchAllIndex >= 0 {
		return fmt.Errorf("advanced_custom.advanced_routes[%d].models catch-all route must be last for incoming_path: %s", index, incomingPath)
	}

	seenInRoute := make(map[string]struct{}, len(normalizedModels))
	for _, model := range normalizedModels {
		if err := validateAdvancedCustomRouteModelRule(index, incomingPath, model); err != nil {
			return err
		}
		if _, exists := seenInRoute[model]; exists {
			return fmt.Errorf("advanced_custom.advanced_routes[%d].models contains duplicate model for incoming_path %s: %s", index, incomingPath, model)
		}
		seenInRoute[model] = struct{}{}
		if existingIndex, exists := state.modelIndexes[model]; exists {
			return fmt.Errorf("advanced_custom.advanced_routes[%d].models overlaps with advanced_routes[%d] for incoming_path %s: %s", index, existingIndex, incomingPath, model)
		}
		state.modelIndexes[model] = index
	}
	return nil
}

func validateAdvancedCustomRouteModelRule(index int, incomingPath string, model string) error {
	if !strings.HasPrefix(model, advancedCustomModelRegexPrefix) {
		return nil
	}
	pattern := strings.TrimPrefix(model, advancedCustomModelRegexPrefix)
	if pattern == "" {
		return fmt.Errorf("advanced_custom.advanced_routes[%d].models regex is empty for incoming_path %s: %s", index, incomingPath, model)
	}
	if _, err := regexp.Compile(pattern); err != nil {
		return fmt.Errorf("advanced_custom.advanced_routes[%d].models regex is invalid for incoming_path %s: %s", index, incomingPath, model)
	}
	return nil
}

func normalizeAdvancedCustomRouteModels(models []string) []string {
	if len(models) == 0 {
		return nil
	}
	normalized := make([]string, 0, len(models))
	for _, model := range models {
		model = strings.TrimSpace(model)
		if model != "" {
			normalized = append(normalized, model)
		}
	}
	return normalized
}

func validateAdvancedCustomUpstreamTarget(index int, upstreamPath string) error {
	if strings.HasPrefix(upstreamPath, "/") {
		if strings.HasPrefix(upstreamPath, "//") {
			return fmt.Errorf("advanced_custom.advanced_routes[%d].upstream_path must be a full URL or a path starting with /", index)
		}
		return nil
	}

	parsedURL, err := url.Parse(upstreamPath)
	if err != nil || parsedURL.Scheme == "" || parsedURL.Host == "" {
		return fmt.Errorf("advanced_custom.advanced_routes[%d].upstream_path must be a full URL or a path starting with /", index)
	}
	if !strings.EqualFold(parsedURL.Scheme, "http") && !strings.EqualFold(parsedURL.Scheme, "https") {
		return fmt.Errorf("advanced_custom.advanced_routes[%d].upstream_path must use http or https", index)
	}
	return nil
}

func validateAdvancedCustomConverterPath(index int, incomingPath string, converter string) error {
	if converter == AdvancedCustomConverterSGLangRerank && (incomingPath == "/v1/rerank" || incomingPath == "/rerank") {
		return nil
	}
	if incomingPath == advancedCustomEndpointPathOpenAIAlphaSearch {
		if converter == advancedCustomConverterNone {
			return nil
		}
		return fmt.Errorf("advanced_custom.advanced_routes[%d].converter does not match incoming_path: %s", index, converter)
	}
	switch converter {
	case advancedCustomConverterNone:
		return nil
	case advancedCustomConverterClaudeMessagesToOpenAIChat,
		advancedCustomConverterClaudeMessagesToOpenAIResponses:
		if incomingPath == "/v1/messages" {
			return nil
		}
	case advancedCustomConverterOpenAIChatToClaudeMessages,
		advancedCustomConverterOpenAIChatToOpenAIResponses,
		advancedCustomConverterOpenAIChatToGeminiContent:
		if incomingPath == "/v1/chat/completions" {
			return nil
		}
	case advancedCustomConverterOpenAIResponsesToOpenAIChat,
		advancedCustomConverterOpenAIResponsesToGemini,
		advancedCustomConverterOpenAIResponsesToClaudeMessages:
		if incomingPath == "/v1/responses" {
			return nil
		}
	case advancedCustomConverterGeminiContentToOpenAIChat,
		advancedCustomConverterGeminiContentToOpenAIResponses:
		if strings.Contains(incomingPath, ":generateContent") || strings.Contains(incomingPath, ":streamGenerateContent") {
			return nil
		}
	}
	return fmt.Errorf("advanced_custom.advanced_routes[%d].converter does not match incoming_path: %s", index, converter)
}

func validateAdvancedCustomRouteAuth(index int, auth *AdvancedCustomRouteAuth) error {
	if auth == nil {
		return nil
	}
	authType := strings.TrimSpace(auth.Type)
	switch authType {
	case AdvancedCustomAuthTypeNone:
		return nil
	case AdvancedCustomAuthTypeHeader, AdvancedCustomAuthTypeQuery:
		if strings.TrimSpace(auth.Name) == "" {
			return fmt.Errorf("advanced_custom.advanced_routes[%d].auth.name is required", index)
		}
		if strings.TrimSpace(auth.Value) == "" {
			return fmt.Errorf("advanced_custom.advanced_routes[%d].auth.value is required", index)
		}
		return nil
	default:
		return fmt.Errorf("advanced_custom.advanced_routes[%d].auth.type is invalid: %s", index, auth.Type)
	}
}
