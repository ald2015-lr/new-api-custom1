package cohere

import (
	"testing"

	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/stretchr/testify/assert"
)

func TestRequestOpenAI2CohereKeepsEveryUserTurn(t *testing.T) {
	for _, tc := range []struct {
		name        string
		messages    []dto.Message
		wantHistory []ChatHistory
		wantMessage string
	}{
		{
			name: "conversation",
			messages: []dto.Message{
				{Role: "system", Content: "be brief"},
				{Role: "user", Content: "my name is Ann"},
				{Role: "assistant", Content: "hello Ann"},
				{Role: "user", Content: "I live in Rome"},
				{Role: "user", Content: "who am I?"},
			},
			wantHistory: []ChatHistory{
				{Role: "SYSTEM", Message: "be brief"},
				{Role: "USER", Message: "my name is Ann"},
				{Role: "CHATBOT", Message: "hello Ann"},
				{Role: "USER", Message: "I live in Rome"},
			},
			wantMessage: "who am I?",
		},
		{
			name: "last user turn is not the last message",
			messages: []dto.Message{
				{Role: "user", Content: "first"},
				{Role: "assistant", Content: "one"},
				{Role: "user", Content: "second"},
				{Role: "assistant", Content: "two"},
			},
			wantHistory: []ChatHistory{
				{Role: "USER", Message: "first"},
				{Role: "CHATBOT", Message: "one"},
				{Role: "CHATBOT", Message: "two"},
			},
			wantMessage: "second",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := requestOpenAI2Cohere(dto.GeneralOpenAIRequest{Model: "command-r", Messages: tc.messages})
			assert.Equal(t, tc.wantHistory, request.ChatHistory)
			assert.Equal(t, tc.wantMessage, request.Message)
		})
	}
}
