package common

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

type StreamEndReason string

const (
	StreamEndReasonNone        StreamEndReason = ""
	StreamEndReasonDone        StreamEndReason = "done"
	StreamEndReasonTimeout     StreamEndReason = "timeout"
	StreamEndReasonClientGone  StreamEndReason = "client_gone"
	StreamEndReasonScannerErr  StreamEndReason = "scanner_error"
	StreamEndReasonHandlerStop StreamEndReason = "handler_stop"
	StreamEndReasonEOF         StreamEndReason = "eof"
	StreamEndReasonPanic       StreamEndReason = "panic"
	StreamEndReasonPingFail    StreamEndReason = "ping_fail"
)

// ResponseOutcome is the protocol-level result of one response, independent of
// how the transport ended. Adaptors mark it from the events they already parse.
type ResponseOutcome string

const (
	ResponseOutcomeUnknown    ResponseOutcome = ""
	ResponseOutcomeCompleted  ResponseOutcome = "completed"
	ResponseOutcomeFailed     ResponseOutcome = "failed"
	ResponseOutcomeIncomplete ResponseOutcome = "incomplete"
	ResponseOutcomeCancelled  ResponseOutcome = "cancelled"
)

const maxStreamErrorEntries = 20

// StreamInterruptedErrorCode marks a stream the upstream cut before its
// terminal event (see helper.ReportStreamInterruption); perf_metrics tells it
// from an error event the upstream sent itself.
const StreamInterruptedErrorCode = "upstream_stream_interrupted"

type StreamErrorEntry struct {
	Message   string
	Timestamp time.Time
}

type StreamStatus struct {
	EndReason StreamEndReason
	EndError  error
	endOnce   sync.Once

	mu         sync.Mutex
	Errors     []StreamErrorEntry
	ErrorCount int

	response         ResponseOutcome
	errorCode        string
	errorType        string
	errorStatus      int
	incompleteReason string
	expectsTerminal  bool
	gatewayFailure   bool

	// noEvent records that the upstream ended the stream without a single data
	// event; nonEventText keeps the start of what it sent instead, and
	// noEventWritten the size of the client response at that point.
	noEvent        bool
	nonEventText   string
	noEventWritten int
}

// StreamOutcome holds classification facts only; upstream messages never
// enter it because they may contain credentials or request content.
type StreamOutcome struct {
	EndReason        StreamEndReason
	HasErrors        bool
	ExpectsTerminal  bool
	Response         ResponseOutcome
	ErrorCode        string
	ErrorType        string
	ErrorStatus      int
	IncompleteReason string
	// GatewayFailure: the failure was raised by the gateway itself while
	// relaying the stream (MarkGatewayFailed), not sent by the upstream as an
	// error event. An upstream that is another new-api also sends errors of
	// type new_api_error, so the type cannot tell the two apart.
	GatewayFailure bool
}

func NewStreamStatus() *StreamStatus {
	return &StreamStatus{}
}

func (s *StreamStatus) SetEndReason(reason StreamEndReason, err error) {
	if s == nil {
		return
	}
	s.endOnce.Do(func() {
		s.EndReason = reason
		s.EndError = err
	})
}

func (s *StreamStatus) RecordError(msg string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ErrorCount++
	if len(s.Errors) < maxStreamErrorEntries {
		s.Errors = append(s.Errors, StreamErrorEntry{
			Message:   msg,
			Timestamp: time.Now(),
		})
	}
}

// ReplaceErrors puts message in place of every error the stream recorded. The
// usage log shows them to the user, who must not read an upstream answer that
// the channel hides. The goroutines of the stream must have ended.
func (s *StreamStatus) ReplaceErrors(message string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.EndError != nil {
		s.EndError = errors.New(message)
	}
	for i := range s.Errors {
		s.Errors[i].Message = message
	}
}

// RequireTerminal declares that the protocol always ends with an explicit
// terminal event, so a stream that ends without one was cut short.
func (s *StreamStatus) RequireTerminal() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expectsTerminal = true
}

// MarkCompleted, MarkIncomplete and MarkCancelled keep the first terminal seen;
// MarkFailed always wins because an error after completion is still a failure.
func (s *StreamStatus) MarkCompleted() {
	s.markTerminal(ResponseOutcomeCompleted, "")
}

func (s *StreamStatus) MarkIncomplete(reason string) {
	s.markTerminal(ResponseOutcomeIncomplete, reason)
}

func (s *StreamStatus) MarkCancelled() {
	s.markTerminal(ResponseOutcomeCancelled, "")
}

func (s *StreamStatus) markTerminal(outcome ResponseOutcome, incompleteReason string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.response != ResponseOutcomeUnknown {
		return
	}
	s.response = outcome
	s.incompleteReason = incompleteReason
}

// MarkFailed records a protocol failure the upstream reported. Empty details
// never erase details recorded earlier, so a bare error envelope keeps the
// structured error.
func (s *StreamStatus) MarkFailed(code, errorType string, status int) {
	s.markFailed(code, errorType, status, false)
}

// MarkGatewayFailed is MarkFailed for an error the gateway raised itself while
// relaying the stream, such as an event it could not parse.
func (s *StreamStatus) MarkGatewayFailed(code, errorType string, status int) {
	s.markFailed(code, errorType, status, true)
}

func (s *StreamStatus) markFailed(code, errorType string, status int, gateway bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.response = ResponseOutcomeFailed
	s.gatewayFailure = gateway
	if code != "" {
		s.errorCode = code
	}
	if errorType != "" {
		s.errorType = errorType
	}
	if status != 0 {
		s.errorStatus = status
	}
}

// MarkNoEvent records that the stream carried no data event, with the start
// of any other text the upstream sent, such as a JSON error body, and the
// size of the client response when the stream ended.
func (s *StreamStatus) MarkNoEvent(nonEventText string, written int) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.noEvent = true
	s.nonEventText = nonEventText
	s.noEventWritten = written
}

// WroteAfterNoEvent reports whether the client response grew after a stream
// without events ended, as when a converting handler closes the client's
// stream with its own final chunk.
func (s *StreamStatus) WroteAfterNoEvent(written int) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.noEvent && written > s.noEventWritten
}

// EndedWithoutEvent reports whether the upstream ended the stream before
// sending a single data event. A client that left first does not count,
// because the upstream may still have been working on the request.
func (s *StreamStatus) EndedWithoutEvent() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.noEvent && s.EndReason != StreamEndReasonClientGone && s.EndReason != StreamEndReasonPingFail
}

// FailedOrInterrupted distinguishes an upstream failure or missing terminal
// event from a completed reply and a client disconnect. It says nothing
// about whether the stream delivered any output before it ended.
func (s *StreamStatus) FailedOrInterrupted() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Only upstream decoders that track output and require a terminal event
	// can distinguish an interrupted generation from a valid empty result.
	if !s.expectsTerminal || s.EndReason == StreamEndReasonClientGone || s.EndReason == StreamEndReasonPingFail {
		return false
	}
	if s.noEvent {
		return true
	}
	switch s.response {
	case ResponseOutcomeFailed, ResponseOutcomeIncomplete:
		return true
	case ResponseOutcomeUnknown:
		// A downstream write failure can stop the handler before the
		// upstream finishes. Only an upstream interruption qualifies.
		return s.EndReason == StreamEndReasonTimeout || s.EndReason == StreamEndReasonScannerErr ||
			s.EndReason == StreamEndReasonEOF || s.EndReason == StreamEndReasonDone
	}
	return false
}

// NonEventText returns what the upstream sent outside SSE events in a stream
// that carried none.
func (s *StreamStatus) NonEventText() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.nonEventText
}

func (s *StreamStatus) ResponseOutcome() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.response)
}

func (s *StreamStatus) ResponseFailed() bool {
	return s.ResponseOutcome() == string(ResponseOutcomeFailed)
}

func (s *StreamStatus) OutcomeSnapshot() StreamOutcome {
	if s == nil {
		return StreamOutcome{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return StreamOutcome{
		EndReason:        s.EndReason,
		HasErrors:        s.ErrorCount > 0,
		ExpectsTerminal:  s.expectsTerminal,
		Response:         s.response,
		ErrorCode:        s.errorCode,
		ErrorType:        s.errorType,
		ErrorStatus:      s.errorStatus,
		IncompleteReason: s.incompleteReason,
		GatewayFailure:   s.gatewayFailure,
	}
}

func (s *StreamStatus) HasErrors() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ErrorCount > 0
}

func (s *StreamStatus) TotalErrorCount() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ErrorCount
}

// Interrupted reports a stream the upstream cut before the response was
// complete: the transport broke, or a protocol that always ends with a
// terminal event ended without one. A response that reached any terminal
// outcome is not interrupted (a failure already carries its own error and
// incomplete is a legitimate end such as max_tokens), and neither is a stream
// whose client went away. perf_metrics counts such a stream as a success when
// the upstream had sent data before it was cut, and as a failure otherwise.
func (s *StreamStatus) Interrupted() bool {
	if s == nil {
		return false
	}
	outcome := s.OutcomeSnapshot()
	if outcome.Response != ResponseOutcomeUnknown {
		return false
	}
	switch outcome.EndReason {
	case StreamEndReasonClientGone, StreamEndReasonPingFail:
		return false
	case StreamEndReasonTimeout, StreamEndReasonScannerErr, StreamEndReasonPanic:
		return true
	}
	return outcome.ExpectsTerminal && outcome.EndReason != StreamEndReasonDone
}

func (s *StreamStatus) IsNormalEnd() bool {
	if s == nil {
		return true
	}
	return s.EndReason == StreamEndReasonDone ||
		s.EndReason == StreamEndReasonEOF ||
		s.EndReason == StreamEndReasonHandlerStop
}

func (s *StreamStatus) Summary() string {
	if s == nil {
		return "StreamStatus<nil>"
	}
	b := &strings.Builder{}
	fmt.Fprintf(b, "reason=%s", s.EndReason)
	if s.EndError != nil {
		fmt.Fprintf(b, " end_error=%q", s.EndError.Error())
	}
	s.mu.Lock()
	if s.ErrorCount > 0 {
		fmt.Fprintf(b, " soft_errors=%d", s.ErrorCount)
	}
	s.mu.Unlock()
	return b.String()
}
