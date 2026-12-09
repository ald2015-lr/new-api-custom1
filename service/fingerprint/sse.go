/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
package fingerprint

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/service/fingerprint/probe"
)

// streamDecoder turns the data of each event of one protocol's stream into
// responseFacts. event reports whether the event carried generated content
// (for TTFT); finish runs once after the last event.
type streamDecoder interface {
	event(data []byte, f *responseFacts) bool
	finish(f *responseFacts)
}

// sseReader splits a text/event-stream into events (WHATWG HTML "server-sent
// events"): "event:" names the event, "data:" lines accumulate its payload,
// a blank line dispatches it, ":" lines are comments, "id:"/"retry:" are
// ignored. Lines end in LF or CRLF. An event left pending at end of input is
// still dispatched, so a stream whose last event lacks the blank line keeps
// it.
type sseReader struct {
	br      *bufio.Reader
	name    string
	data    []byte
	hasData bool
}

// next returns the next event's name and data, or io.EOF.
func (s *sseReader) next() (string, []byte, error) {
	for {
		line, err := s.br.ReadBytes('\n')
		if len(line) == 0 && err != nil {
			if err == io.EOF && s.hasData {
				name, data := s.take()
				return name, data, nil
			}
			return "", nil, err
		}
		line = bytes.TrimSuffix(bytes.TrimSuffix(line, []byte("\n")), []byte("\r"))
		switch {
		case len(line) == 0:
			if s.hasData {
				name, data := s.take()
				return name, data, nil
			}
			s.name = ""
		case line[0] == ':':
		default:
			field, value, found := bytes.Cut(line, []byte(":"))
			if found {
				value = bytes.TrimPrefix(value, []byte(" "))
			}
			switch string(field) {
			case "event":
				s.name = string(value)
			case "data":
				s.data = append(s.data, value...)
				s.data = append(s.data, '\n')
				s.hasData = true
			}
		}
		if err != nil {
			if s.hasData {
				name, data := s.take()
				return name, data, nil
			}
			return "", nil, err
		}
	}
}

func (s *sseReader) take() (string, []byte) {
	name, data := s.name, bytes.TrimSuffix(s.data, []byte("\n"))
	s.name, s.data, s.hasData = "", nil, false
	return name, data
}

// readStream reads an event stream (at most MaxResponseBody bytes) into out:
// the raw stream as Body, every event as SSEEvents, the decoded answer, TTFT
// and the envelope class of the last JSON event. It returns an error when
// the stream was cut, oversized, carried an error event or ended before its
// protocol's end marker.
func readStream(r io.Reader, p Protocol, start time.Time, out *ProbeResponse) error {
	var decoder streamDecoder
	switch p {
	case ProtocolOpenAIChat:
		decoder = chatStream{}
	case ProtocolOpenAIResponses:
		decoder = &responsesStream{}
	case ProtocolAnthropic:
		decoder = &anthropicStream{}
	case ProtocolGemini:
		decoder = geminiStream{}
	}
	var raw bytes.Buffer
	limited := &io.LimitedReader{R: r, N: MaxResponseBody + 1}
	reader := &sseReader{br: bufio.NewReader(io.TeeReader(limited, &raw))}
	var f responseFacts
	var lastJSON []byte
	firstData := time.Duration(-1)
	var readErr error
	for {
		name, data, err := reader.next()
		if err != nil {
			if err != io.EOF {
				readErr = err
			}
			break
		}
		elapsed := time.Since(start)
		if firstData < 0 {
			firstData = elapsed
		}
		isObject := common.GetJsonType(data) == "object"
		if name == "" && isObject {
			var typed struct {
				Type string `json:"type"`
			}
			if common.Unmarshal(data, &typed) == nil {
				name = typed.Type
			}
		}
		if name == "" {
			name = "message"
		}
		out.SSEEvents = append(out.SSEEvents, SSEEvent{Name: boundText(name, 128), Data: compactEventData(data)})
		if isObject {
			lastJSON = data
		}
		if decoder.event(data, &f) && out.TTFT == 0 {
			out.TTFT = elapsed
		}
	}
	decoder.finish(&f)
	f.apply(p, out)
	if out.TTFT == 0 && firstData > 0 {
		out.TTFT = firstData
	}
	out.Envelope = probe.EnvelopeClass(lastJSON)
	out.Body = raw.Bytes()
	if len(out.Body) > MaxResponseBody {
		out.Body = out.Body[:MaxResponseBody]
		out.Truncated = true
	}
	switch {
	case readErr != nil:
		return fmt.Errorf("fingerprint: read stream: %w", readErr)
	case out.Truncated:
		return ErrResponseTooLarge
	case f.upstreamErr != nil:
		return ErrIncompleteResponse
	case !f.terminal:
		return fmt.Errorf("%w: the stream ended before its end marker", ErrIncompleteResponse)
	}
	return nil
}

// Strings longer than longEventString bytes are cut to shortEventString
// bytes when an event would exceed MaxSSEEventData.
const (
	longEventString  = 160
	shortEventString = 96
)

// compactEventData removes insignificant whitespace from a JSON payload and
// bounds it to MaxSSEEventData bytes: first by cutting long string values
// (signatures, encrypted content) to a prefix ending in "...", which keeps
// the JSON valid, then, if still too long, by cutting the text itself. A
// payload that is not JSON (such as "[DONE]") only gets the final cut. It
// scans the JSON text by hand because it is a lexical filter: it never
// decodes a value, so the stored excerpt keeps the upstream's member order,
// number literals and escapes, which no common.* helper offers (there is no
// compaction without re-encoding).
func compactEventData(data []byte) string {
	compact := data
	if common.GetJsonType(data) == "object" || common.GetJsonType(data) == "array" {
		compact = make([]byte, 0, len(data))
		inString, escaped := false, false
		for _, c := range data {
			if inString {
				compact = append(compact, c)
				switch {
				case escaped:
					escaped = false
				case c == '\\':
					escaped = true
				case c == '"':
					inString = false
				}
				continue
			}
			switch c {
			case ' ', '\t', '\n', '\r':
				continue
			case '"':
				inString = true
			}
			compact = append(compact, c)
		}
		if len(compact) > MaxSSEEventData {
			compact = shortenJSONStrings(compact)
		}
	}
	if len(compact) <= MaxSSEEventData {
		return string(compact)
	}
	return boundText(string(compact), MaxSSEEventData)
}

// shortenJSONStrings cuts every string token of compact JSON longer than
// longEventString bytes to about shortEventString bytes plus "...", at a
// boundary that splits neither an escape sequence nor a UTF-8 sequence.
func shortenJSONStrings(compact []byte) []byte {
	out := make([]byte, 0, MaxSSEEventData)
	for i := 0; i < len(compact); {
		if compact[i] != '"' {
			out = append(out, compact[i])
			i++
			continue
		}
		// Find the closing quote of this string token.
		end := i + 1
		for end < len(compact) && compact[end] != '"' {
			if compact[end] == '\\' {
				end++
			}
			end++
		}
		if end >= len(compact) {
			return append(out, compact[i:]...)
		}
		token := compact[i+1 : end]
		if len(token) <= longEventString {
			out = append(out, compact[i:end+1]...)
			i = end + 1
			continue
		}
		cut := 0
		for cut < shortEventString {
			step := 1
			if token[cut] == '\\' {
				step = 2
				if cut+1 < len(token) && token[cut+1] == 'u' {
					step = 6
				}
			} else if token[cut] >= utf8.RuneSelf {
				_, step = utf8.DecodeRune(token[cut:])
			}
			if cut+step > len(token) {
				break
			}
			cut += step
		}
		out = append(out, '"')
		out = append(out, token[:cut]...)
		out = append(out, `..."`...)
		i = end + 1
	}
	return out
}
