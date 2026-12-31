package openai

import (
	"fmt"
	"strings"
	"sync"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relay/requestplugin"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"

	"github.com/bytedance/gopkg/util/gopool"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
)

func OpenaiRealtimeHandler(c *gin.Context, info *relaycommon.RelayInfo) (*types.NewAPIError, *dto.RealtimeUsage) {
	if info == nil || info.ClientWs == nil || info.TargetWs == nil {
		return types.NewError(fmt.Errorf("invalid websocket connection"), types.ErrorCodeBadResponse), nil
	}

	info.IsStream = true
	clientConn := info.ClientWs
	targetConn := info.TargetWs

	clientClosed := make(chan struct{})
	targetClosed := make(chan struct{})
	sendChan := make(chan []byte, 100)
	receiveChan := make(chan []byte, 100)
	errChan := make(chan error, 1)
	// The first error ends the session; nobody waits for a later one.
	fail := func(err error) {
		select {
		case errChan <- err:
		default:
		}
	}

	meter := &realtimeMeter{}

	// The request plugins answer the client and cancel upstream responses
	// from either reader, so each socket takes one writer at a time.
	var clientWriteMu, targetWriteMu sync.Mutex
	writeClient := func(message []byte) error {
		clientWriteMu.Lock()
		defer clientWriteMu.Unlock()
		return helper.WssString(c, clientConn, string(message))
	}
	writeTarget := func(message []byte) error {
		targetWriteMu.Lock()
		defer targetWriteMu.Unlock()
		return helper.WssString(c, targetConn, string(message))
	}
	plugins := requestplugin.NewRealtime(c, info, func(message []byte) {
		if err := writeClient(message); err != nil {
			fail(fmt.Errorf("error writing to client: %v", err))
		}
	}, func(message []byte) {
		if err := writeTarget(message); err != nil {
			fail(fmt.Errorf("error writing to target: %v", err))
		}
	})
	if plugins != nil {
		// The consume log reads what the plugins did once the session ends.
		defer plugins.Close(info)
	}

	gopool.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				fail(fmt.Errorf("panic in client reader: %v", r))
			}
		}()
		for {
			select {
			case <-c.Done():
				return
			default:
				_, message, err := clientConn.ReadMessage()
				if err != nil {
					if !websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway) {
						fail(fmt.Errorf("error reading from client: %v", err))
					}
					close(clientClosed)
					return
				}

				realtimeEvent := &dto.RealtimeEvent{}
				err = common.Unmarshal(message, realtimeEvent)
				if err != nil {
					fail(fmt.Errorf("error unmarshalling message: %v", err))
					return
				}
				if plugins != nil {
					patched, dropped := plugins.ClientEvent(realtimeEvent.Type, message)
					if dropped {
						continue
					}
					if patched != nil {
						message, realtimeEvent = patched, &dto.RealtimeEvent{}
						if err = common.Unmarshal(message, realtimeEvent); err != nil {
							fail(fmt.Errorf("error unmarshalling message: %v", err))
							return
						}
					}
				}

				if err = meter.fromClient(c, info, realtimeEvent); err != nil {
					fail(fmt.Errorf("error counting text token: %v", err))
					return
				}

				err = writeTarget(message)
				if err != nil {
					fail(fmt.Errorf("error writing to target: %v", err))
					return
				}

				select {
				case sendChan <- message:
				default:
				}
			}
		}
	})

	gopool.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				fail(fmt.Errorf("panic in target reader: %v", r))
			}
		}()
		for {
			select {
			case <-c.Done():
				return
			default:
				_, message, err := targetConn.ReadMessage()
				if err != nil {
					if !websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway) {
						fail(fmt.Errorf("error reading from target: %v", err))
					}
					close(targetClosed)
					return
				}
				realtimeEvent := &dto.RealtimeEvent{}
				err = common.Unmarshal(message, realtimeEvent)
				if err != nil {
					fail(fmt.Errorf("error unmarshalling message: %v", err))
					return
				}

				// quota is what a response.done costs.
				quota, err := meter.fromUpstream(c, info, realtimeEvent)
				if err != nil {
					fail(err)
					return
				}

				// A new-api upstream upgrades before it bills, so its own balance
				// failure arrives as an error event. On a channel that hides
				// those, the client gets the channel's message in its place;
				// usage above was counted from the upstream's event.
				if realtimeEvent.Type == dto.RealtimeEventTypeError && realtimeEvent.Error != nil {
					if masked := service.MaskUpstreamQuotaError(c, types.WithOpenAIError(*realtimeEvent.Error, 0)); masked != nil {
						logger.LogInfo(c, common.LogText("upstream balance error hidden behind the message of channel #%d", c.GetInt("channel_id")))
						masked.SetMessage(common.MessageWithRequestId(masked.Error(), c.GetString(common.RequestIdKey)))
						if message, err = common.Marshal(&dto.RealtimeEvent{Type: dto.RealtimeEventTypeError, EventId: helper.GetLocalRealtimeID(c), Error: common.GetPointer(masked.ToOpenAIError())}); err != nil {
							fail(fmt.Errorf("error marshalling message: %v", err))
							return
						}
					}
				}

				if plugins != nil {
					var responseUsage *dto.RealtimeUsage
					if realtimeEvent.Response != nil {
						responseUsage = realtimeEvent.Response.Usage
					}
					plugins.ServerEvent(realtimeEvent.Type, message, responseUsage, quota)
				} else if err = writeClient(message); err != nil {
					fail(fmt.Errorf("error writing to client: %v", err))
					return
				}

				select {
				case receiveChan <- message:
				default:
				}
			}
		}
	})

	select {
	case <-clientClosed:
	case <-targetClosed:
	case err := <-errChan:
		//return service.OpenAIErrorWrapper(err, "realtime_error", http.StatusInternalServerError), nil
		logger.LogError(c, common.LogText("realtime error: %s", err.Error()))
	case <-c.Done():
	}

	return nil, meter.close()
}

// realtimeMeter adds up what a session uses and charges it answer by answer. Both
// readers count into it. Once it is closed, nothing more counts: the usage that
// close returns is what the session is settled for.
type realtimeMeter struct {
	charging sync.Mutex // held while an answer is charged, so that close waits for that
	cost     int        // of answered; guarded by charging

	mu       sync.Mutex        // of the fields below and those of RelayInfo that the counting uses
	answered dto.RealtimeUsage // of all answers the upstream has finished
	open     dto.RealtimeUsage // counted here since the last of them
	closed   bool
}

// fromClient counts an event on its way to the upstream.
func (m *realtimeMeter) fromClient(c *gin.Context, info *relaycommon.RelayInfo, event *dto.RealtimeEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil
	}
	if event.Type == dto.RealtimeEventTypeSessionUpdate && event.Session != nil && event.Session.Tools != nil {
		info.RealtimeTools = event.Session.Tools
	}
	return m.countLocked(c, info, event, true)
}

// fromUpstream counts an event on its way to the client. A response.done is
// charged at once, by the usage it states or else by what was counted here; cost
// is what it adds to the cost of the session. An error ends the session: the user
// or the token cannot pay any more. The answer still counts.
func (m *realtimeMeter) fromUpstream(c *gin.Context, info *relaycommon.RelayInfo, event *dto.RealtimeEvent) (cost int, err error) {
	done := event.Type == dto.RealtimeEventTypeResponseDone
	if done {
		m.charging.Lock()
		defer m.charging.Unlock()
	}
	used, err := m.countFromUpstream(c, info, event)
	if err != nil {
		return 0, fmt.Errorf("error counting text token: %v", err)
	}
	if !done || used == nil {
		return 0, nil
	}
	logger.LogInfo(c, common.LogText("realtime streaming sumUsage: %v", used))
	total, err := service.PreWssConsumeQuota(c, info, used)
	if err != nil {
		return 0, fmt.Errorf("error consume usage: %w", err)
	}
	cost, m.cost = total-m.cost, total
	return cost, nil
}

// countFromUpstream returns the usage of all answers so far, nil when the
// session has ended.
func (m *realtimeMeter) countFromUpstream(c *gin.Context, info *relaycommon.RelayInfo, event *dto.RealtimeEvent) (*dto.RealtimeUsage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, nil
	}
	info.SetFirstResponseTime()
	// Output of any kind, also one that is not counted here, or a finished
	// response. One that failed before its output is no answer.
	if strings.HasPrefix(event.Type, "response.") && strings.HasSuffix(event.Type, ".delta") ||
		event.Type == dto.RealtimeEventTypeResponseDone && (event.Response == nil || event.Response.Status != "failed") {
		common.SetContextKey(c, constant.ContextKeyAnswered, true)
	}
	switch event.Type {
	case dto.RealtimeEventTypeResponseDone:
		if event.Response != nil && event.Response.Usage != nil {
			// Bounded answer by answer: odd counts of one must not change what
			// the others cost.
			usage := service.BoundRealtimeUsage(info, *event.Response.Usage)
			if usage.TotalTokens == 0 {
				usage.TotalTokens = usage.InputTokens + usage.OutputTokens
			}
			addRealtimeUsage(&m.answered, usage)
		} else {
			if err := m.countLocked(c, info, event, true); err != nil {
				return nil, err
			}
			info.IsFirstRequest = false
			addRealtimeUsage(&m.answered, &m.open)
		}
		m.open = dto.RealtimeUsage{}
	case dto.RealtimeEventTypeSessionUpdated, dto.RealtimeEventTypeSessionCreated:
		if session := event.Session; session != nil {
			// update audio format
			info.InputAudioFormat = common.GetStringIfEmpty(session.InputAudioFormat, info.InputAudioFormat)
			info.OutputAudioFormat = common.GetStringIfEmpty(session.OutputAudioFormat, info.OutputAudioFormat)
		}
	default:
		if err := m.countLocked(c, info, event, false); err != nil {
			return nil, err
		}
	}
	answered := m.answered
	return &answered, nil
}

func (m *realtimeMeter) countLocked(c *gin.Context, info *relaycommon.RelayInfo, event *dto.RealtimeEvent, input bool) error {
	textToken, audioToken, err := service.CountTokenRealtime(info, *event, info.UpstreamModelName)
	if err != nil {
		return err
	}
	logger.LogInfo(c, common.LogText("type: %s, textToken: %d, audioToken: %d", event.Type, textToken, audioToken))
	m.open.TotalTokens += textToken + audioToken
	if input {
		m.open.InputTokens += textToken + audioToken
		m.open.InputTokenDetails.TextTokens += textToken
		m.open.InputTokenDetails.AudioTokens += audioToken
	} else {
		m.open.OutputTokens += textToken + audioToken
		m.open.OutputTokenDetails.TextTokens += textToken
		m.open.OutputTokenDetails.AudioTokens += audioToken
	}
	return nil
}

// close ends the counting and returns the usage of the session, with what was
// counted of an answer that broke off.
func (m *realtimeMeter) close() *dto.RealtimeUsage {
	m.charging.Lock()
	defer m.charging.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	addRealtimeUsage(&m.answered, &m.open)
	return &m.answered
}

func addRealtimeUsage(total *dto.RealtimeUsage, usage *dto.RealtimeUsage) {
	total.TotalTokens += usage.TotalTokens
	total.InputTokens += usage.InputTokens
	total.OutputTokens += usage.OutputTokens
	total.InputTokenDetails.CachedTokens += usage.InputTokenDetails.CachedTokens
	if details := usage.InputTokenDetails.CachedTokensDetails; details != nil && details.AudioTokens != nil {
		audio := *details.AudioTokens
		if before := total.InputTokenDetails.CachedTokensDetails; before != nil {
			audio += *before.AudioTokens
		}
		total.InputTokenDetails.CachedTokensDetails = &dto.CachedTokenDetails{AudioTokens: &audio}
	}
	total.InputTokenDetails.TextTokens += usage.InputTokenDetails.TextTokens
	total.InputTokenDetails.AudioTokens += usage.InputTokenDetails.AudioTokens
	total.OutputTokenDetails.TextTokens += usage.OutputTokenDetails.TextTokens
	total.OutputTokenDetails.AudioTokens += usage.OutputTokenDetails.AudioTokens
}
