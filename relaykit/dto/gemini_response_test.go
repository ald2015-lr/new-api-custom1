package dto

import (
	"testing"

	kitutil "github.com/QuantumNous/new-api/relaykit/relayconvert/kitutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGeminiChatResponseUsageMetadataPresence(t *testing.T) {
	var missing GeminiChatResponse
	require.NoError(t, kitutil.Unmarshal([]byte(`{"candidates":[]}`), &missing))
	assert.False(t, missing.HasUsageMetadata)
	assert.Nil(t, missing.GetUsageMetadata())

	var empty GeminiChatResponse
	require.NoError(t, kitutil.Unmarshal([]byte(`{"candidates":[],"usageMetadata":{}}`), &empty))
	assert.True(t, empty.HasUsageMetadata)
	require.NotNil(t, empty.GetUsageMetadata())
	assert.False(t, HasGeminiUsageMetadataTokens(empty.GetUsageMetadata()))

	var populated GeminiChatResponse
	require.NoError(t, kitutil.Unmarshal([]byte(`{"candidates":[],"usageMetadata":{"promptTokenCount":3}}`), &populated))
	assert.True(t, populated.HasUsageMetadata)
	require.NotNil(t, populated.GetUsageMetadata())
	assert.True(t, HasGeminiUsageMetadataTokens(populated.GetUsageMetadata()))
}

func TestGeminiChatResponseMarshalKeepsUsageMetadataField(t *testing.T) {
	data, err := kitutil.Marshal(GeminiChatResponse{})
	require.NoError(t, err)
	assert.Contains(t, string(data), `"usageMetadata"`)
}

// Some upstreams and proxies write usageMetadata counts as 8.0 or "8" and
// finishReason as its enum number. Such a frame still decodes, with integer
// counts; a fractional count still fails, since a token is never billed in part.
func TestGeminiChatResponseAcceptsIntegralCountsAndFinishReasonNumbers(t *testing.T) {
	frame := func(usage string, finishReason string) []byte {
		return []byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"w008 "}]},"index":0,"finishReason":` +
			finishReason + `}],"usageMetadata":` + usage + `}`)
	}
	for _, tc := range []struct {
		name         string
		data         []byte
		wantFinish   string
		wantPrompt   int
		wantOutput   int
		wantTotal    int
		wantDetailed int
	}{
		{"float counts", frame(`{"promptTokenCount":10,"candidatesTokenCount":8.0,"totalTokenCount":18.0}`, `"STOP"`), "STOP", 10, 8, 18, 0},
		{"string counts", frame(`{"promptTokenCount":"10","candidatesTokenCount":"8","totalTokenCount":" 18 "}`, `"STOP"`), "STOP", 10, 8, 18, 0},
		{"exponent counts", frame(`{"promptTokenCount":1e1,"candidatesTokenCount":8E0,"totalTokenCount":1.8e1}`, `"STOP"`), "STOP", 10, 8, 18, 0},
		{"float detail counts", frame(`{"promptTokenCount":10,"candidatesTokenCount":8,"totalTokenCount":18,"candidatesTokensDetails":[{"modality":"TEXT","tokenCount":8.0}]}`, `"STOP"`), "STOP", 10, 8, 18, 8},
		{"finish reason number", frame(`{"promptTokenCount":10,"candidatesTokenCount":8,"totalTokenCount":18}`, `1`), "STOP", 10, 8, 18, 0},
		{"finish reason number and float counts", frame(`{"promptTokenCount":10,"candidatesTokenCount":8.0,"totalTokenCount":18}`, `2`), "MAX_TOKENS", 10, 8, 18, 0},
		{"finish reason number beyond the shared enum", frame(`{"promptTokenCount":10}`, `9`), "OTHER", 10, 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var response GeminiChatResponse
			require.NoError(t, kitutil.Unmarshal(tc.data, &response))
			require.Len(t, response.Candidates, 1)
			require.Len(t, response.Candidates[0].Content.Parts, 1)
			assert.Equal(t, "w008 ", response.Candidates[0].Content.Parts[0].Text)
			require.NotNil(t, response.Candidates[0].FinishReason)
			assert.Equal(t, tc.wantFinish, *response.Candidates[0].FinishReason)
			usage := response.GetUsageMetadata()
			require.NotNil(t, usage)
			assert.Equal(t, tc.wantPrompt, usage.PromptTokenCount)
			assert.Equal(t, tc.wantOutput, usage.CandidatesTokenCount)
			assert.Equal(t, tc.wantTotal, usage.TotalTokenCount)
			if tc.wantDetailed > 0 {
				require.Len(t, usage.CandidatesTokensDetails, 1)
				assert.Equal(t, tc.wantDetailed, usage.CandidatesTokensDetails[0].TokenCount)
			}
		})
	}

	for _, usage := range []string{`{"candidatesTokenCount":8.5}`, `{"candidatesTokenCount":"8.5"}`, `{"candidatesTokenCount":"eight"}`, `{"candidatesTokenCount":1e300}`} {
		var response GeminiChatResponse
		assert.Error(t, kitutil.Unmarshal(frame(usage, `"STOP"`), &response), usage)
	}
}
