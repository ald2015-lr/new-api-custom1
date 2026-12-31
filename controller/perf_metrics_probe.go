package controller

import (
	"cmp"
	"context"
	"errors"
	"math"
	"net/http"
	"runtime/debug"
	"slices"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	perfmetrics "github.com/QuantumNous/new-api/pkg/perf_metrics"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/perf_metrics_setting"

	"github.com/gin-gonic/gin"
	"golang.org/x/sync/singleflight"
	"gorm.io/gorm"
)

const (
	// perfProbeMaxChannels is the most channels one probe tests, the first
	// by priority; the rest are counted in skipped_channels.
	perfProbeMaxChannels = 10
	perfProbeParallel    = 3
	// perfProbeCooldown is how long after a probe of a model ended this node
	// refuses another probe of it.
	perfProbeCooldown = 10 * time.Second
	// perfProbeMessageBytes bounds the error text reported per channel: an
	// upstream's error body is quoted whole.
	perfProbeMessageBytes = 1000
	// perfProbeModelRunes is the length of abilities.model.
	perfProbeModelRunes = 255
)

// perfProbeTimeout ends a probe before the 60 s a default nginx proxy waits
// for an answer; channels whose test has not ended by then are reported as
// timed out. Tests shorten it.
var perfProbeTimeout = 50 * time.Second

type perfProbeResult struct {
	ChannelID     int            `json:"channel_id"`
	ChannelName   string         `json:"channel_name"`
	Success       bool           `json:"success"`
	LatencyMs     int64          `json:"latency_ms"`
	Message       string         `json:"message"`
	MessageKey    string         `json:"message_key,omitempty"`
	MessageParams map[string]any `json:"message_params,omitempty"`
	Recorded      bool           `json:"recorded"`
	// CountsAsSuccess is how the recorded test counts in the model's status:
	// true also for a failed test whose upstream answered with a rejection
	// such as a 400. False when the test was not recorded.
	CountsAsSuccess bool `json:"counts_as_success"`
}

type perfProbeData struct {
	Model           string            `json:"model"`
	Results         []perfProbeResult `json:"results"`
	SkippedChannels int               `json:"skipped_channels"`
}

// perfProbeOutcome is what one probe flight hands every request that shares
// it: the data, or how long the model must still wait.
type perfProbeOutcome struct {
	data *perfProbeData
	wait time.Duration
}

var (
	// perfProbeFlights runs one probe per model at a time on this node;
	// requests that arrive meanwhile share its answer.
	perfProbeFlights singleflight.Group
	perfProbeMu      sync.Mutex
	// perfProbeFinished is when the last probe of each model ended, kept for
	// perfProbeCooldown.
	perfProbeFinished = map[string]time.Time{}
	// perfProbeNow is the clock of the cooldown and of the summary cache
	// clears after channel-page tests; tests move it.
	perfProbeNow = time.Now
)

// channelTestClearInterval is the least time between two clears of this
// node's summary cache after channel-page tests. The page's batch test sends
// a test per model, several a second, and every clear makes each visitor of
// the model square read the summary anew instead of sharing one reading.
const channelTestClearInterval = 5 * time.Second

var (
	channelTestClearMu      sync.Mutex
	channelTestClearedAt    time.Time
	channelTestClearPending bool
	// channelTestClearLater calls run after wait; tests call it when they
	// choose.
	channelTestClearLater = func(wait time.Duration, run func()) { time.AfterFunc(wait, run) }
)

// clearSummaryCacheAfterChannelTest shows a channel-page test's sample on
// this node's model square: the summary cache is cleared at once, or, within
// channelTestClearInterval of the last such clear, once when that interval
// ends, for every test recorded meanwhile.
func clearSummaryCacheAfterChannelTest() {
	channelTestClearMu.Lock()
	defer channelTestClearMu.Unlock()
	if channelTestClearPending {
		return
	}
	wait := channelTestClearInterval - perfProbeNow().Sub(channelTestClearedAt)
	if wait <= 0 {
		channelTestClearedAt = perfProbeNow()
		perfmetrics.ClearSummaryCache()
		return
	}
	channelTestClearPending = true
	channelTestClearLater(wait, func() {
		channelTestClearMu.Lock()
		defer channelTestClearMu.Unlock()
		channelTestClearPending = false
		channelTestClearedAt = perfProbeNow()
		perfmetrics.ClearSummaryCache()
	})
}

// ProbePerfMetricsModel tests every enabled channel of a model once (at most
// perfProbeMaxChannels), as the channel page's test with that model and the
// endpoint detected does, and records the results in the model square's
// status at once, so an administrator sees a repaired model turn green
// without waiting for users' requests. Channels keep their status, and each
// test is billed and logged as a channel test.
func ProbePerfMetricsModel(c *gin.Context) {
	var request struct {
		Model string `json:"model"`
	}
	if err := common.DecodeJson(c.Request.Body, &request); err != nil || request.Model == "" || utf8.RuneCountInString(request.Model) > perfProbeModelRunes {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return
	}
	channels, skipped, err := perfProbeChannels(request.Model)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if len(channels) == 0 {
		common.ApiErrorT(c, "No enabled channel serves this model")
		return
	}
	testUserID, err := resolveChannelTestUserID(c)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if wait := perfProbeWait(request.Model); wait > 0 {
		refusePerfProbe(c, wait)
		return
	}
	value, _, _ := perfProbeFlights.Do(request.Model, func() (any, error) {
		// A probe that ended between the check above and this flight counts.
		if wait := perfProbeWait(request.Model); wait > 0 {
			return perfProbeOutcome{wait: wait}, nil
		}
		results, recorded := runPerfProbe(request.Model, channels, testUserID)
		succeeded := 0
		for _, result := range results {
			if result.Success {
				succeeded++
			}
		}
		common.SysLog(common.LogText("perf probe by user %d of model %q: %d channels tested, %d succeeded, %d recorded, %d skipped",
			testUserID, request.Model, len(results), succeeded, recorded, skipped))
		if recorded > 0 {
			perfmetrics.ClearSummaryCache()
		}
		perfProbeMu.Lock()
		perfProbeFinished[request.Model] = perfProbeNow()
		perfProbeMu.Unlock()
		return perfProbeOutcome{data: &perfProbeData{Model: request.Model, Results: results, SkippedChannels: skipped}}, nil
	})
	outcome := value.(perfProbeOutcome)
	if outcome.data == nil {
		refusePerfProbe(c, outcome.wait)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    outcome.data,
	})
}

// perfProbeChannels returns the enabled channels with an enabled ability for
// modelName that a probe tests, by priority (highest first) and then id, and
// how many more there are. The order is made here, as PostgreSQL and MySQL
// sort a missing priority differently.
func perfProbeChannels(modelName string) ([]*model.Channel, int, error) {
	ids, err := model.GetEnabledChannelIdsForModel(modelName)
	if err != nil {
		return nil, 0, err
	}
	channels := make([]*model.Channel, 0, len(ids))
	for _, id := range ids {
		channel, err := model.CacheGetChannel(id)
		if err != nil {
			channel, err = model.GetChannelById(id, true)
			if errors.Is(err, gorm.ErrRecordNotFound) {
				continue
			}
			if err != nil {
				return nil, 0, err
			}
		}
		if channel.Status == common.ChannelStatusEnabled {
			channels = append(channels, channel)
		}
	}
	slices.SortFunc(channels, func(a, b *model.Channel) int {
		return cmp.Or(cmp.Compare(b.GetPriority(), a.GetPriority()), cmp.Compare(a.Id, b.Id))
	})
	if len(channels) > perfProbeMaxChannels {
		return channels[:perfProbeMaxChannels], len(channels) - perfProbeMaxChannels, nil
	}
	return channels, 0, nil
}

// perfProbeWait forgets probes that ended perfProbeCooldown ago and returns
// how long modelName must still wait before another probe, 0 if none.
func perfProbeWait(modelName string) time.Duration {
	now := perfProbeNow()
	perfProbeMu.Lock()
	defer perfProbeMu.Unlock()
	for name, finished := range perfProbeFinished {
		if now.Sub(finished) >= perfProbeCooldown {
			delete(perfProbeFinished, name)
		}
	}
	finished, ok := perfProbeFinished[modelName]
	if !ok {
		return 0
	}
	return perfProbeCooldown - now.Sub(finished)
}

func refusePerfProbe(c *gin.Context, wait time.Duration) {
	c.Header("Retry-After", strconv.Itoa(max(1, int(math.Ceil(wait.Seconds())))))
	common.ApiErrorStatus(c, http.StatusTooManyRequests, common.NewMessage("This model was just checked. Try again in a few seconds"))
}

// perfProbeRun is one probe under way: the results in channel order, each
// one a timed out result until its test ends, guarded by mu until the probe
// answers and sets closed.
type perfProbeRun struct {
	ctx      context.Context
	model    string
	userID   int
	mu       sync.Mutex
	closed   bool
	results  []perfProbeResult
	recorded int
}

// runPerfProbe tests channels with modelName, perfProbeParallel at a time,
// for at most perfProbeTimeout, on a context of its own so that a closed page
// does not stop the tests halfway. It returns the results in channel order
// and how many were recorded. What a test finds after the probe answered is
// neither reported nor recorded.
func runPerfProbe(modelName string, channels []*model.Channel, testUserID int) ([]perfProbeResult, int) {
	ctx, cancel := context.WithTimeout(context.Background(), perfProbeTimeout)
	defer cancel()
	run := &perfProbeRun{ctx: ctx, model: modelName, userID: testUserID, results: make([]perfProbeResult, len(channels))}
	for i, channel := range channels {
		run.results[i] = perfProbeResult{ChannelID: channel.Id, ChannelName: channel.Name, Message: "Timed out", MessageKey: "Timed out"}
	}
	// A test starts only once it holds a slot, taken here in channel order,
	// so the channels users are served by first are tested first and those
	// left untested at the deadline are the last ones.
	slots := make(chan struct{}, perfProbeParallel)
	var tests sync.WaitGroup
	for i, channel := range channels {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
		tests.Go(func() {
			defer func() { <-slots }()
			run.test(i, channel)
		})
	}
	done := make(chan struct{})
	go func() {
		tests.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
	run.mu.Lock()
	defer run.mu.Unlock()
	run.closed = true
	return slices.Clone(run.results), run.recorded
}

// test runs the channel test of channels[i] and keeps its result, unless the
// probe answered already. A failure once the deadline passed stays timed
// out, and nothing is recorded after it. The result is kept before the
// database is asked where to record it, and that lookup holds no lock, so
// a slow database delays neither the answer nor the other tests; a result
// whose recording was not done when the probe answered reads as not
// recorded, and is not recorded later. A panic in the relay pipeline is
// logged and reported, outside gin's recovery.
func (p *perfProbeRun) test(i int, channel *model.Channel) {
	defer func() {
		if r := recover(); r != nil {
			common.SysError(common.LogText("channel #%d test panicked: %v\n%s", channel.Id, r, string(debug.Stack())))
			p.mu.Lock()
			defer p.mu.Unlock()
			if !p.closed {
				const stopped = "The channel test stopped unexpectedly"
				p.results[i] = perfProbeResult{ChannelID: channel.Id, ChannelName: channel.Name, Message: stopped, MessageKey: stopped}
			}
		}
	}()
	started := time.Now()
	tested := testChannel(p.ctx, channel, p.userID, p.model, "", shouldUseStreamForAutomaticChannelTest(channel))
	latencyMs := time.Since(started).Milliseconds()
	result := perfProbeResult{ChannelID: channel.Id, ChannelName: channel.Name, LatencyMs: latencyMs,
		Success: tested.localErr == nil && tested.newAPIError == nil}
	if !result.Success {
		if p.ctx.Err() != nil {
			return
		}
		err := tested.localErr
		if err == nil {
			err = tested.newAPIError
		}
		err = common.PublicError(err)
		result.Message = err.Error()
		if len(result.Message) > perfProbeMessageBytes {
			cut := perfProbeMessageBytes
			for cut > 0 && !utf8.RuneStart(result.Message[cut]) {
				cut--
			}
			result.Message = result.Message[:cut]
		}
		var message *common.Message
		if errors.As(err, &message) {
			result.MessageKey, result.MessageParams = message.Key, message.Params
		}
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.results[i] = result
	p.mu.Unlock()
	if p.ctx.Err() != nil {
		return
	}
	samples := channelTestPerfSamples(channel, tested, latencyMs)
	if len(samples) == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.ctx.Err() != nil {
		return
	}
	for _, sample := range samples {
		perfmetrics.Record(sample)
	}
	p.results[i].Recorded = true
	p.results[i].CountsAsSuccess = samples[0].Success
	p.recorded++
}

// recordChannelTestPerf records a channel test in the model square's status
// (see channelTestPerfSamples) and reports whether it did.
func recordChannelTestPerf(channel *model.Channel, result testResult, latencyMs int64) bool {
	samples := channelTestPerfSamples(channel, result, latencyMs)
	for _, sample := range samples {
		perfmetrics.Record(sample)
	}
	return len(samples) > 0
}

// channelTestPerfSamples returns what a channel test adds to the model
// square's status of the tested model: one sample for each group whose
// ability for it is enabled on the channel, none if it adds nothing. A test
// counts as a relay request does: only latency (a test's short answer would
// distort the throughput), classified on the upstream's status after the
// channel's status code mapping (an upstream's rejection of the request, such
// as a 400, is a success), and nothing for a test that never sent its request
// or a NovelAI test, which reads the account instead of using the model.
// Callers leave out tests their own context stopped: the canceled request
// reads as a connection failure.
func channelTestPerfSamples(channel *model.Channel, result testResult, latencyMs int64) []perfmetrics.Sample {
	if !perf_metrics_setting.GetSetting().Enabled || result.context == nil || channel.Type == constant.ChannelTypeNovelAI {
		return nil
	}
	if result.newAPIError == nil && result.localErr != nil {
		return nil
	}
	statusCodeMapping := channel.GetStatusCodeMapping()
	outcome := perfmetrics.ClassifyChannelTestOutcome(result.newAPIError, func(upstream *types.NewAPIError) {
		service.ResetStatusCode(upstream, statusCodeMapping)
	})
	if outcome == perfmetrics.OutcomeIgnored {
		return nil
	}
	modelName := common.GetContextKeyString(result.context, constant.ContextKeyOriginalModel)
	if modelName == "" {
		return nil
	}
	groups, err := model.GetEnabledAbilityGroups(channel.Id, modelName)
	if err != nil {
		return nil
	}
	samples := make([]perfmetrics.Sample, 0, len(groups))
	for _, group := range groups {
		samples = append(samples, perfmetrics.Sample{Model: modelName, Group: group, LatencyMs: latencyMs, Success: outcome == perfmetrics.OutcomeSuccess})
	}
	return samples
}
