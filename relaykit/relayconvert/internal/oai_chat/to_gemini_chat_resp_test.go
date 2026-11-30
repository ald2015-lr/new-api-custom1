package oaichat

import (
	"testing"

	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/relayconvert/convmeta"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResponseOpenAI2GeminiMapsTextToolFinishReasonAndUsage(t *testing.T) {
	msg := dto.Message{
		Role:    "assistant",
		Content: "hello",
	}
	msg.SetToolCalls([]dto.ToolCallRequest{
		{
			ID:   "call_1",
			Type: "function",
			Function: dto.FunctionRequest{
				Name:      "lookup",
				Arguments: `{"q":"x"}`,
			},
		},
	})

	resp := ResponseOpenAI2Gemini(&dto.OpenAITextResponse{
		Model: "gpt-test",
		Choices: []dto.OpenAITextResponseChoice{
			{
				Index:        2,
				Message:      msg,
				FinishReason: "length",
			},
		},
		Usage: dto.Usage{
			PromptTokens:     11,
			CompletionTokens: 5,
			TotalTokens:      16,
		},
	}, nil)

	assert.Equal(t, 11, resp.UsageMetadata.PromptTokenCount)
	assert.Equal(t, 5, resp.UsageMetadata.CandidatesTokenCount)
	assert.Equal(t, 16, resp.UsageMetadata.TotalTokenCount)
	require.NotNil(t, resp.UsageMetadata.BillingUsage)
	require.NotNil(t, resp.UsageMetadata.BillingUsage.OpenAIUsage)
	assert.Equal(t, dto.BillingUsageSourceOAIChat, resp.UsageMetadata.BillingUsage.Source)
	assert.Equal(t, dto.BillingUsageSemanticOpenAI, resp.UsageMetadata.BillingUsage.Semantic)
	assert.Equal(t, 11, resp.UsageMetadata.BillingUsage.OpenAIUsage.PromptTokens)
	assert.Equal(t, 5, resp.UsageMetadata.BillingUsage.OpenAIUsage.CompletionTokens)
	assert.Equal(t, 16, resp.UsageMetadata.BillingUsage.OpenAIUsage.TotalTokens)
	assert.Nil(t, resp.UsageMetadata.BillingUsage.OpenAIUsage.BillingUsage)
	require.Len(t, resp.Candidates, 1)
	assert.Equal(t, int64(2), resp.Candidates[0].Index)
	require.NotNil(t, resp.Candidates[0].FinishReason)
	assert.Equal(t, "MAX_TOKENS", *resp.Candidates[0].FinishReason)
	require.Len(t, resp.Candidates[0].Content.Parts, 2)
	assert.Equal(t, "hello", resp.Candidates[0].Content.Parts[0].Text)
	require.NotNil(t, resp.Candidates[0].Content.Parts[1].FunctionCall)
	assert.Equal(t, "lookup", resp.Candidates[0].Content.Parts[1].FunctionCall.FunctionName)
	assert.Equal(t, map[string]any{"q": "x"}, resp.Candidates[0].Content.Parts[1].FunctionCall.Arguments)
}

func TestStreamResponseOpenAI2GeminiMapsToolCallFinishReasonAndUsage(t *testing.T) {
	resp := StreamResponseOpenAI2Gemini(&dto.ChatCompletionsStreamResponse{
		Choices: []dto.ChatCompletionsStreamResponseChoice{
			{
				Index:        1,
				FinishReason: geminiRespPtr("tool_calls"),
				Delta: dto.ChatCompletionsStreamResponseChoiceDelta{
					ToolCalls: []dto.ToolCallResponse{
						{
							Type: "function",
							Function: dto.FunctionResponse{
								Name:      "lookup",
								Arguments: `{"q":"x"}`,
							},
						},
					},
				},
			},
		},
		Usage: &dto.Usage{
			PromptTokens:     13,
			CompletionTokens: 8,
			TotalTokens:      21,
		},
	}, &convmeta.Values{})

	require.NotNil(t, resp)
	assert.Equal(t, 13, resp.UsageMetadata.PromptTokenCount)
	assert.Equal(t, 8, resp.UsageMetadata.CandidatesTokenCount)
	assert.Equal(t, 21, resp.UsageMetadata.TotalTokenCount)
	require.NotNil(t, resp.UsageMetadata.BillingUsage)
	require.NotNil(t, resp.UsageMetadata.BillingUsage.OpenAIUsage)
	assert.Equal(t, 13, resp.UsageMetadata.BillingUsage.OpenAIUsage.PromptTokens)
	assert.Equal(t, 8, resp.UsageMetadata.BillingUsage.OpenAIUsage.CompletionTokens)
	require.Len(t, resp.Candidates, 1)
	assert.Equal(t, int64(1), resp.Candidates[0].Index)
	require.NotNil(t, resp.Candidates[0].FinishReason)
	assert.Equal(t, "STOP", *resp.Candidates[0].FinishReason)
	require.Len(t, resp.Candidates[0].Content.Parts, 1)
	require.NotNil(t, resp.Candidates[0].Content.Parts[0].FunctionCall)
	assert.Equal(t, "lookup", resp.Candidates[0].Content.Parts[0].FunctionCall.FunctionName)
	assert.Equal(t, map[string]any{"q": "x"}, resp.Candidates[0].Content.Parts[0].FunctionCall.Arguments)
}

// Some OpenAI-compatible upstreams send finish_reason before their last text:
// on the role chunk, or "stop" on every chunk. Such a finish is provisional: a
// Gemini client still gets all of the text, and the last finish reason the
// upstream sent comes after the last text.
func TestChatToGeminiStreamStateKeepsTextAfterAnEarlyFinishReason(t *testing.T) {
	chunk := func(text string, finishReason string) *dto.ChatCompletionsStreamResponse {
		choice := dto.ChatCompletionsStreamResponseChoice{}
		choice.Delta.SetContentString(text)
		if finishReason != "" {
			choice.FinishReason = geminiRespPtr(finishReason)
		}
		return &dto.ChatCompletionsStreamResponse{Choices: []dto.ChatCompletionsStreamResponseChoice{choice}}
	}
	usageChunk := func() *dto.ChatCompletionsStreamResponse {
		return &dto.ChatCompletionsStreamResponse{
			Choices: []dto.ChatCompletionsStreamResponseChoice{},
			Usage:   &dto.Usage{PromptTokens: 5, CompletionTokens: 3, TotalTokens: 8},
		}
	}

	for _, tc := range []struct {
		name       string
		chunks     []*dto.ChatCompletionsStreamResponse
		wantFinish string
	}{
		{"finish on the role chunk", []*dto.ChatCompletionsStreamResponse{chunk("", "stop"), chunk("w1 ", ""), chunk("w2 ", ""), chunk("w3 ", ""), usageChunk()}, "STOP"},
		{"finish on every chunk", []*dto.ChatCompletionsStreamResponse{chunk("w1 ", "stop"), chunk("w2 ", "stop"), chunk("w3 ", "stop"), usageChunk()}, "STOP"},
		{"text after a finish, then a finish", []*dto.ChatCompletionsStreamResponse{chunk("w1 ", "stop"), chunk("w2 ", ""), chunk("w3 ", "stop"), usageChunk()}, "STOP"},
		{"the last finish reason wins", []*dto.ChatCompletionsStreamResponse{chunk("w1 ", "stop"), chunk("w2 ", ""), chunk("w3 ", "length"), usageChunk()}, "MAX_TOKENS"},
		{"no finish after the text keeps the earlier one", []*dto.ChatCompletionsStreamResponse{chunk("w1 ", "length"), chunk("w2 ", ""), chunk("w3 ", ""), usageChunk()}, "MAX_TOKENS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := NewChatToGeminiStreamState()
			var frames []*dto.GeminiChatResponse
			for _, c := range tc.chunks {
				converted, err := state.ConvertChunk(c, &convmeta.Values{})
				require.NoError(t, err)
				frames = append(frames, converted...)
			}
			final, err := state.Finalize(&convmeta.Values{})
			require.NoError(t, err)
			frames = append(frames, final...)
			require.NotEmpty(t, frames)

			var text string
			lastText, lastFinish := -1, -1
			finishReason := ""
			for i, frame := range frames {
				for _, candidate := range frame.Candidates {
					for _, part := range candidate.Content.Parts {
						if part.Text != "" {
							text += part.Text
							lastText = i
						}
					}
					if candidate.FinishReason != nil {
						lastFinish = i
						finishReason = *candidate.FinishReason
					}
				}
			}
			assert.Equal(t, "w1 w2 w3 ", text)
			assert.Equal(t, tc.wantFinish, finishReason)
			assert.GreaterOrEqual(t, lastFinish, lastText, "the stream must not end with text after its finish reason")
			assert.Equal(t, 8, frames[len(frames)-1].UsageMetadata.TotalTokenCount)
		})
	}
}

func geminiRespPtr[T any](value T) *T {
	return &value
}
