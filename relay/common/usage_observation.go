package common

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/QuantumNous/new-api/relaykit/types"
)

// usageObservationEnabled is the switch of the passive usage observer: the
// settlement hook and the upstream request id capture do nothing while it is
// off, apart from one atomic load.
var usageObservationEnabled atomic.Bool

// SetUsageObservationEnabled turns the passive usage observation on or off.
func SetUsageObservationEnabled(enabled bool) {
	usageObservationEnabled.Store(enabled)
}

// UsageObservationEnabled reports whether the passive usage observation is on.
func UsageObservationEnabled() bool {
	return usageObservationEnabled.Load()
}

// Usage states of an observed reply. They describe what settlement saw in
// relayed traffic and are not the usage states of audit requests.
const (
	UsageStateReported                  = "reported"
	UsageStateEstimated                 = "estimated"
	UsageStateFailed                    = "failed"
	UsageStateMissingClaudeNonStream    = "missing_claude_nonstream"
	UsageStateMissingResponsesNonStream = "missing_responses_nonstream"
	UsageStateMissingOther              = "missing_other"
)

// Outcome classes of an observed reply. An incomplete stream is
// UsageOutcomeIncompletePrefix followed by its sanitized reason.
const (
	UsageOutcomeCompleted             = "completed"
	UsageOutcomeIncompletePrefix      = "incomplete:"
	UsageOutcomeFailed                = "failed"
	UsageOutcomeCancelled             = "cancelled"
	UsageOutcomeEnded                 = "ended"
	UsageOutcomeClientGone            = "client_gone"
	UsageOutcomeInterrupted           = "interrupted"
	UsageOutcomeUnknown               = "unknown"
	UsageOutcomeNonStream             = "nonstream"
	UsageOutcomeRejectedContentFilter = "rejected:content_filter"
	UsageOutcomeRejectedRefusal       = "rejected:refusal"
	UsageOutcomeRejectedBlocked       = "rejected:blocked"
	UsageOutcomeRejectedOther         = "rejected:other"
)

// Whether the client asked for reasoning, as far as its request says.
const (
	ReasoningRequestedUnknown int8 = -1
	ReasoningRequestedNo      int8 = 0
	ReasoningRequestedYes     int8 = 1
)

// Reasons an observed reply was not token-checked although its model has a
// token framing.
const (
	TokenSkipNotOpenAIChat   = "not_openai_chat"
	TokenSkipPassthrough     = "passthrough"
	TokenSkipPromptRewritten = "prompt_rewritten"
	TokenSkipNotPlainText    = "not_plain_text"
	TokenSkipTooLarge        = "too_large"
	TokenSkipFillSuspect     = "fill_suspect"
)

// TokenCheckMaxTextBytes bounds the prompt text one observation copies for
// the token check (the default of the passive method's token suite). Larger
// prompts are skipped as too_large.
const TokenCheckMaxTextBytes = 64 << 10

// UsageObservation is the read-only value snapshot of one settled text reply
// the passive observer receives. It holds numbers and categories only, plus
// transient prompt texts in TokenCheck: no user, token, group, address,
// request id value or upstream origin.
type UsageObservation struct {
	EndUnixMilli int64
	// ChannelID is the channel of the attempt that answered.
	ChannelID   int
	PublicModel string
	// ClientFormat is the format the client spoke; FinalFormat the one sent upstream.
	ClientFormat types.RelayFormat
	FinalFormat  types.RelayFormat
	Stream       bool
	RetryIndex   int
	// TTFTMillis and GenMillis are -1 unless a stream sent a response.
	TTFTMillis  int64
	GenMillis   int64
	TotalMillis int64
	UsageState  string
	// Semantic is the usage semantic billing applied: "anthropic" or "openai".
	Semantic           string
	PromptTokens       int
	CompletionTokens   int
	CacheReadTokens    int
	CacheCreateTokens  int
	ReasoningTokens    int
	Outcome            string
	ReasoningRequested int8
	// RequestIDClass is the UpstreamRequestIDClass of the answering attempt,
	// "" when the attempt did not go through the relay HTTP client.
	RequestIDClass string
	// TokenCheck is nil unless the reply is an eligible OpenAI pure-text chat.
	TokenCheck *TokenCheckInput
	// TokenSkip is the reason a token check was wanted but not possible.
	TokenSkip string
}

// TokenCheckInput carries cloned prompt texts to the observer's worker, which
// counts their tokens and drops them. Its String and GoString methods print
// sizes only, so formatting an observation never prints a prompt.
type TokenCheckInput struct {
	// Effort is the reasoning effort the client asked for, "" when absent.
	Effort   string
	Messages []TokenCheckMessage
}

type TokenCheckMessage struct {
	Role string
	Text string
}

func (in TokenCheckInput) String() string {
	bytes := 0
	for _, message := range in.Messages {
		bytes += len(message.Text)
	}
	return fmt.Sprintf("token-check{messages:%d, bytes:%d}", len(in.Messages), bytes)
}

func (in TokenCheckInput) GoString() string {
	return in.String()
}

func (m TokenCheckMessage) String() string {
	return fmt.Sprintf("token-check-message{role:%s, bytes:%d}", m.Role, len(m.Text))
}

func (m TokenCheckMessage) GoString() string {
	return m.String()
}

// upstreamRequestIDHeaders are the response headers that carry an upstream
// request id, in the order UpstreamRequestIDClass checks them.
var upstreamRequestIDHeaders = []string{"request-id", "x-request-id", "x-oneapi-request-id", "apim-request-id", "x-amzn-requestid", "x-ms-request-id"}

// UpstreamRequestIDHeaders returns the headers UpstreamRequestIDClass
// checks, in its order, for the method record that pins the grammar.
func UpstreamRequestIDHeaders() []string {
	return slices.Clone(upstreamRequestIDHeaders)
}

// UpstreamRequestIDClass describes the format of an upstream response's
// request id without keeping its value (grammar rid-class-v1): the first
// present header of upstreamRequestIDHeaders, then "uuid" for a canonical
// UUID, otherwise the lower-cased letter prefix with its "_" or "-", the
// character set of the rest and the length, for example
// "request-id:req_:b62:29". It is "none" when no header carries an id.
func UpstreamRequestIDClass(h http.Header) string {
	for _, name := range upstreamRequestIDHeaders {
		value := strings.TrimSpace(h.Get(name))
		if value == "" {
			continue
		}
		uuid := len(value) == 36
		for i := 0; uuid && i < len(value); i++ {
			if i == 8 || i == 13 || i == 18 || i == 23 {
				uuid = value[i] == '-'
				continue
			}
			ch := value[i]
			uuid = '0' <= ch && ch <= '9' || 'a' <= ch && ch <= 'f' || 'A' <= ch && ch <= 'F'
		}
		if uuid {
			return name + ":uuid"
		}

		letters := 0
		for letters < len(value) && ('a' <= value[letters] && value[letters] <= 'z' || 'A' <= value[letters] && value[letters] <= 'Z') {
			letters++
		}
		prefix, rest := "", value
		if letters >= 1 && letters <= 12 && letters < len(value) && (value[letters] == '_' || value[letters] == '-') {
			prefix, rest = strings.ToLower(value[:letters+1]), value[letters+1:]
		}

		dec, hex, b62, b64u := true, true, true, true
		for i := range len(rest) {
			ch := rest[i]
			digit := '0' <= ch && ch <= '9'
			letter := 'a' <= ch && ch <= 'z' || 'A' <= ch && ch <= 'Z'
			dec = dec && digit
			hex = hex && (digit || 'a' <= ch && ch <= 'f' || 'A' <= ch && ch <= 'F')
			b62 = b62 && (digit || letter)
			b64u = b64u && (digit || letter || ch == '_' || ch == '-')
		}
		charset := "other"
		switch {
		case dec:
			charset = "dec"
		case hex:
			charset = "hex"
		case b62:
			charset = "b62"
		case b64u:
			charset = "b64u"
		}

		length := strconv.Itoa(len(value))
		if len(value) > 64 {
			length = "65+"
		}
		return name + ":" + prefix + ":" + charset + ":" + length
	}
	return "none"
}
