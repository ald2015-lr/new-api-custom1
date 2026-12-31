package ratio_setting

import (
	"testing"

	"github.com/QuantumNous/new-api/setting/model_setting"
	"github.com/stretchr/testify/assert"
)

func TestFormatMatchingModelNameDoesNotStripBase(t *testing.T) {
	assert.Equal(t, "qwen3-max@thinking:on", FormatMatchingModelName("qwen3-max@thinking:on"))
	assert.Equal(t, "claude-3-7-sonnet-thinking", FormatMatchingModelName("claude-3-7-sonnet-thinking"))
	assert.Equal(t, "gemini-2.5-flash-thinking-*", FormatMatchingModelName("gemini-2.5-flash-thinking-8192"))
	assert.Equal(t, "gpt-4-gizmo-*", FormatMatchingModelName("gpt-4-gizmo-abc"))
}

func TestRoutingMatchModelNameStripsThenWildcards(t *testing.T) {
	assert.Equal(t, "qwen3-max", RoutingMatchModelName("qwen3-max@thinking:on@temperature:0.2"))
	assert.Equal(t, "claude-3-7-sonnet", RoutingMatchModelName("claude-3-7-sonnet-thinking"))
	assert.Equal(t, "gemini-2.5-flash-thinking-*", RoutingMatchModelName("gemini-2.5-flash-thinking-8192"))
	assert.Equal(t, "gpt-5.1-codex-max", RoutingMatchModelName("gpt-5.1-codex-max"))

	geminiSettings := model_setting.GetGeminiSettings()
	old := geminiSettings.ThinkingAdapterEnabled
	geminiSettings.ThinkingAdapterEnabled = true
	t.Cleanup(func() { geminiSettings.ThinkingAdapterEnabled = old })
	assert.Equal(t, "gemini-2.5-flash", RoutingMatchModelName("gemini-2.5-flash-thinking-8192"))
}

func TestRoutingMatchModelNamePreservesExemptAtName(t *testing.T) {
	settings := model_setting.GetGlobalSettings()
	original := append([]string(nil), settings.ThinkingModelBlacklist...)
	t.Cleanup(func() { settings.ThinkingModelBlacklist = original })
	settings.ThinkingModelBlacklist = append(original, "re:.*@sha256:.*")

	assert.Equal(t, "opaque@sha256:deadbeef", RoutingMatchModelName("opaque@sha256:deadbeef"))
	assert.Equal(t, "kimi-k2-thinking", RoutingMatchModelName("kimi-k2-thinking"))
}

// Without a completion ratio of the administrator, the gpt-3.5 models with a
// built-in input price cost what OpenAI asks for their output: $1.50 for the
// $0.50 models, $2.00 for the $1.00 and $1.50 ones, $4.00 for the $3.00 ones.
// Other names keep the default ratio.
func TestGPT35CompletionRatiosFollowTheOfficialPrices(t *testing.T) {
	for name, output := range map[string]float64{
		"gpt-3.5-turbo":          1.5,
		"gpt-3.5-turbo-0125":     1.5,
		"gpt-3.5-turbo-1106":     2,
		"gpt-3.5-turbo-0613":     2,
		"gpt-3.5-turbo-instruct": 2,
		"gpt-3.5-turbo-16k":      4,
		"gpt-3.5-turbo-16k-0613": 4,
	} {
		input := defaultModelRatio[name] * 2 // ratio 1 is $2 per million tokens
		assert.InDelta(t, output, input*ResolveCompletionRatio(name, nil).Ratio, 1e-9, name)

		configured := 7.0
		assert.Equal(t, CompletionRatioInfo{Ratio: configured}, ResolveCompletionRatio(name, &configured), name)
	}
	assert.Equal(t, 2.0, ResolveCompletionRatio("gpt-3.5-turbo-of-a-provider", nil).Ratio)
}
