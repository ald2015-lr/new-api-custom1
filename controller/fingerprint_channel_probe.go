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
package controller

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"runtime/debug"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/fingerprint"

	"github.com/gin-gonic/gin"
)

// channelProbeExecutor sends fingerprint probes through one channel's relay
// adaptor, as a channel test does: the channel diagnosis path. The answer is
// the client-format body new-api wrote, and TTFT is new-api's first upstream
// data line. Each probe records a root-owned "Model test" consume log marked
// fingerprint_probe, charges nothing, and advances a multi-key channel's
// polling key; it never updates the channel's response time or status. Safe
// for concurrent use.
type channelProbeExecutor struct {
	channelID int
	// exchange sends the request: exchangeWithChannel in production.
	exchange func(c *gin.Context, channel *model.Channel, relayFormat types.RelayFormat,
		request dto.Request, endpointLabel string, probe bool) (channelExchange, testResult)
}

var _ fingerprint.ProbeExecutor = (*channelProbeExecutor)(nil)

// newChannelProbeExecutor returns the executor of channel channelID, which is
// loaded at every probe. It is fingerprint.Deps.NewChannelExecutor.
func newChannelProbeExecutor(channelID int) (fingerprint.ProbeExecutor, error) {
	if channelID <= 0 {
		return nil, common.NewMessage("Channel {{id}} cannot be probed", map[string]any{"id": channelID})
	}
	return &channelProbeExecutor{channelID: channelID, exchange: exchangeWithChannel}, nil
}

// Do sends req through the channel; see fingerprint.ProbeExecutor for the
// error contract. An upstream non-2xx answer comes back parsed with a nil
// error, as long as its body was read whole. The per-request timeout comes from ctx, or is
// fingerprint.DefaultProbeTimeout when ctx has no deadline. Every key of the
// channel is removed from what it returns.
func (e *channelProbeExecutor) Do(ctx context.Context, req fingerprint.ProbeRequest) (out fingerprint.ProbeResponse, err error) {
	started := time.Now()
	var wrote atomic.Bool
	var redactor fingerprint.Redactor
	defer func() {
		if r := recover(); r != nil {
			// Only the panic value's type is printed: the value can be built
			// from a response and carry probe text.
			common.SysError(common.LogText("fingerprint channel probe of channel #%d recovered from a panic (%T)\n%s", e.channelID, r, string(debug.Stack())))
			out, err = fingerprint.ProbeResponse{RequestSent: wrote.Load()}, errors.New("fingerprint: channel probe failed")
			return
		}
		redactor.Response(&out)
		err = redactor.Error(err)
	}()
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, fingerprint.DefaultProbeTimeout)
		defer cancel()
	}

	channel, err := model.CacheGetChannel(e.channelID)
	if err != nil {
		channel, err = model.GetChannelById(e.channelID, true)
		if err != nil {
			return fingerprint.ProbeResponse{}, err
		}
	}
	// The types a channel test refuses, and NovelAI, which a channel test
	// never asks to generate because every generation spends Anlas.
	plugin, bound := service.PluginOfChannel(channel)
	providerChannel := bound && plugin.Meta.HasProviderPart()
	if (slices.Contains(unsupportedTestChannelTypes, channel.Type) && !providerChannel) || channel.Type == constant.ChannelTypeNovelAI {
		return fingerprint.ProbeResponse{}, common.NewMessage("Channel {{id}} cannot be probed", map[string]any{"id": channel.Id})
	}
	secrets := []string{channel.Key}
	for _, key := range channel.GetKeys() {
		secrets = append(secrets, key, strings.TrimSpace(key))
	}
	redactor = fingerprint.NewRedactor(secrets...)

	// Never the audit account: the channel diagnosis path runs as root, as
	// the automatic channel test does.
	userID, err := resolveChannelTestUserID(nil)
	if err != nil {
		return fingerprint.ProbeResponse{}, err
	}
	call, err := fingerprint.ClientRequest(req)
	if err != nil {
		return fingerprint.ProbeResponse{}, err
	}
	var relayFormat types.RelayFormat
	switch req.Protocol {
	case fingerprint.ProtocolOpenAIChat:
		relayFormat = types.RelayFormatOpenAI
	case fingerprint.ProtocolOpenAIResponses:
		relayFormat = types.RelayFormatOpenAIResponses
	case fingerprint.ProtocolAnthropic:
		relayFormat = types.RelayFormatClaude
	case fingerprint.ProtocolGemini:
		relayFormat = types.RelayFormatGemini
	default:
		return fingerprint.ProbeResponse{}, fmt.Errorf("fingerprint: unsupported protocol %q", req.Protocol)
	}
	// The relay's upstream request carries ctx (c.Request's context), so the
	// trace reports when the probe was completely written.
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				wrote.Store(true)
			}
		},
	})

	w := httptest.NewRecorder()
	c, setup := newChannelTestContext(ctx, w, channel, userID, req.Model, call.Path, call.Body)
	if setup.localErr != nil {
		return fingerprint.ProbeResponse{}, setup.localErr
	}
	defer common.CleanupBodyStorage(c)
	// The production parser, with its bound on the max_tokens-family fields.
	request, err := helper.GetAndValidateRequest(c, relayFormat)
	if err != nil {
		return fingerprint.ProbeResponse{}, err
	}

	ex, exchanged := e.exchange(c, channel, relayFormat, request, string(req.Protocol), true)
	if ex.status != 0 && ex.status != http.StatusOK {
		// The upstream's answer, parsed as every executor parses an error
		// envelope: not a Go error, unless the body exceeded the limit
		// (ErrResponseTooLarge) or could not be read whole.
		out, err = fingerprint.ReadResponse(bytes.NewReader(ex.errorBody), fingerprint.ResponseMeta{
			Protocol: req.Protocol,
			Status:   ex.status,
			Header:   ex.header,
			Start:    ex.info.StartTime,
		})
		if ex.errorBodyErr != nil {
			err = fmt.Errorf("fingerprint: read response: %w", ex.errorBodyErr)
		}
		return out, err
	}
	if exchanged.localErr != nil {
		return fingerprint.ProbeResponse{RequestSent: wrote.Load()}, exchanged.localErr
	}

	out, err = fingerprint.ReadResponse(bytes.NewReader(w.Body.Bytes()), fingerprint.ResponseMeta{
		Protocol: req.Protocol,
		Stream:   req.Stream,
		Status:   http.StatusOK,
		// The recorder's header carries the content type new-api answered with.
		Header: w.Header(),
		Start:  ex.info.StartTime,
	})
	out.Headers = fingerprint.KeepHeaders(ex.header)
	// The body was read from memory, so the parser's timings say nothing:
	// TTFT is new-api's first upstream data line, and latency ends when the
	// relay finished the answer.
	out.TTFT = 0
	if req.Stream && ex.info.HasSendResponse() {
		out.TTFT = ex.info.FirstResponseTime.Sub(ex.info.StartTime)
	}
	out.Latency = ex.respondedAt.Sub(ex.info.StartTime)
	fingerprint.NormalizeRelayedUsage(&out, req.Stream)

	// Recorded where a channel test records: only for an answer that passes
	// the channel test's check, so an error payload or an empty stream in a
	// 200 answer records nothing. A reply without usage logs the prompt
	// estimate even when not streamed: the upstream may have billed it.
	if validateTestResponseBody(w.Body.Bytes(), req.Stream) == nil {
		usage, _ := coerceTestUsage(ex.usage, true, ex.info.GetEstimatePromptTokens())
		recordChannelTestLog(c, channel, userID, ex, usage, started, true)
	}
	return out, err
}
