package common

import (
	"errors"

	"github.com/QuantumNous/new-api/relaykit/types"
)

// UpstreamAnswer wraps the error of an upstream's answer with what the
// performance metrics need to know about its body and the relay error has no
// place for. Its text is the wrapped error's, so nothing the client or a log
// gets changes.
type UpstreamAnswer struct {
	error
	// Message is the upstream's own error message when the error's text leaves
	// it out: a body the relay could not parse as an error object, such as the
	// JSON array Gemini's OpenAI-compatible endpoint answers.
	Message string
	// Empty marks an empty_response whose 200 body was a well-formed answer
	// that held no content (Gemini's usageMetadata without candidates), not
	// an error object or an empty object that a proxy answered with 200.
	Empty bool
}

func (e *UpstreamAnswer) Unwrap() error {
	return e.error
}

// KeepUpstreamMessage keeps on err the upstream's own message that err's text
// leaves out (see UpstreamAnswer.Message).
func KeepUpstreamMessage(err *types.NewAPIError, message string) {
	if message == "" {
		return
	}
	if kept := upstreamAnswerOf(err); kept != nil {
		kept.Message = message
	}
}

// MarkEmptyAnswer notes on err, an empty_response, that the upstream's body
// was a well-formed answer without content (see UpstreamAnswer.Empty).
func MarkEmptyAnswer(err *types.NewAPIError) {
	if kept := upstreamAnswerOf(err); kept != nil {
		kept.Empty = true
	}
}

// upstreamAnswerOf returns the UpstreamAnswer in err's chain, wrapping err's
// error in a new one when there is none; nil when err has no error to wrap.
func upstreamAnswerOf(err *types.NewAPIError) *UpstreamAnswer {
	if err == nil || err.Err == nil {
		return nil
	}
	var kept *UpstreamAnswer
	if errors.As(err.Err, &kept) {
		return kept
	}
	kept = &UpstreamAnswer{error: err.Err}
	err.Err = kept
	return kept
}
