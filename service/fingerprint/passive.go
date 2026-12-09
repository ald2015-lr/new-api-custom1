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
	"cmp"
	"context"
	"math"
	"math/rand/v2"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/setting/operation_setting"
)

// Passive observation (dp §6): every node samples the settled replies of
// audited models, aggregates them in memory per (hour, channel, model) and
// merges the cells into its own fp_passive_stats rows every minute. Only
// numbers and categories are kept; the prompt texts of a token check live
// in memory between Observe and the worker's count, and are blanked right
// after.

const (
	passiveDefaultQueueSize     = 4096
	passiveDefaultFlushInterval = 60 * time.Second
	passiveDefaultConfigRefresh = 15 * time.Second
	passiveIndexInterval        = 5 * time.Minute
	passiveDefaultTextBudget    = 16 << 20
	// passiveNodeIDMaxBytes is the size of fp_passive_stats.node_id.
	passiveNodeIDMaxBytes = 128
	// passiveMaxCellFailures consecutive failed merges drop a cell.
	passiveMaxCellFailures = 10
	// passiveMapMaxKeys bounds the category maps of a row ("other" included).
	passiveMapMaxKeys = 32
	passiveMapOther   = "other"
	// passiveRequestIDUnset counts replies whose attempt did not go through
	// the relay HTTP client (no request id class).
	passiveRequestIDUnset = "unset"
	// passiveLogInterval keeps a repeated log line to one per minute.
	passiveLogInterval = 60
)

// PassiveOptions configure StartPassive. Zero values take the defaults.
type PassiveOptions struct {
	// NodeID is common.NodeName, cut to 128 bytes.
	NodeID string
	// StartWorker starts the worker goroutine (production). Without it
	// nothing processes the queue until Flush, which then works inline.
	StartWorker bool
	// QueueSize bounds the queued observations (default 4096).
	QueueSize int
	// FlushInterval is the period of the worker's DB flush (default 60 s);
	// a negative value turns the periodic flush off (tests).
	FlushInterval time.Duration
	// ConfigRefresh is the period of the settings reload (default 15 s);
	// the model index is rebuilt every 5 minutes.
	ConfigRefresh time.Duration
	// TextBudgetBytes bounds the cloned prompt text in flight (default
	// 16 MiB).
	TextBudgetBytes int64
	Now             func() time.Time
}

// PassiveRuntime are the counters of one node's aggregator.
type PassiveRuntime struct {
	Enabled      bool    `json:"enabled"`
	SampleRate   float64 `json:"sample_rate"`
	Models       int     `json:"models"`
	Received     int64   `json:"received"`
	Dropped      int64   `json:"dropped"`
	TextDropped  int64   `json:"text_dropped"`
	Processed    int64   `json:"processed"`
	Unaudited    int64   `json:"unaudited"`
	WorkerPanics int64   `json:"worker_panics"`
	FlushErrors  int64   `json:"flush_errors"`
	CellsDropped int64   `json:"cells_dropped"`
	QueueLen     int     `json:"queue_len"`
	TextInFlight int64   `json:"text_in_flight"`
	LastFlushAt  int64   `json:"last_flush_at"`
}

// passiveConfig is the published configuration of the hot path; it is
// replaced wholesale and never changed once published.
type passiveConfig struct {
	enabled bool
	rate    float64
	// models maps a public model name to its entry.
	models map[string]passiveModel
	suite  PassiveSuite
}

// passiveModel is one audited model of the index.
type passiveModel struct {
	ModelKey string
	// Framing is nil when the model gets no token check.
	Framing *TokenFraming
}

// passiveCellKey is the key of one in-memory cell.
type passiveCellKey struct {
	hour    int64
	channel int
	model   string
}

// passiveCell is the delta of one cell since its last successful merge.
type passiveCell struct {
	counts   passiveCounts
	failures int
}

// PassiveAggregator is one node's passive observer. It implements the
// relay usage observer interface (Sample and Observe).
type PassiveAggregator struct {
	opts   PassiveOptions
	ctx    context.Context
	nodeID string

	cfg      atomic.Pointer[passiveConfig]
	queue    chan relaycommon.UsageObservation
	flushReq chan chan error
	worker   bool

	// cells belong to the worker, or, without one, to the caller of Flush
	// under inlineMu.
	cells    map[passiveCellKey]*passiveCell
	inlineMu sync.Mutex

	// refreshMu serializes Refresh; indexAt is when the model index was
	// last built.
	refreshMu sync.Mutex
	indexAt   time.Time

	received, dropped, textDropped, processed, unaudited    atomic.Int64
	workerPanics, flushErrors, cellsDropped, textInFlight   atomic.Int64
	lastFlushAt, panicLoggedAt, corruptLoggedAt, indexLogAt atomic.Int64
}

// passiveNodeID is the node_id of a node: name cut to 128 bytes (at a
// rune boundary), "node" when empty, and a leading "@" replaced so no node
// takes the daily rows' id (model.FpPassiveDailyNode).
func passiveNodeID(name string) string {
	name = strings.TrimSpace(name)
	if len(name) > passiveNodeIDMaxBytes {
		cut := passiveNodeIDMaxBytes
		for cut > 0 && !utf8.RuneStart(name[cut]) {
			cut--
		}
		name = name[:cut]
	}
	if strings.HasPrefix(name, "@") {
		name = "_" + name[1:]
	}
	return cmp.Or(name, "node")
}

// StartPassive builds the aggregator of this node. It starts the worker
// goroutine, which loads the configuration at once and stops with ctx,
// only when opts.StartWorker is set.
func StartPassive(ctx context.Context, opts PassiveOptions) *PassiveAggregator {
	if opts.QueueSize <= 0 {
		opts.QueueSize = passiveDefaultQueueSize
	}
	if opts.FlushInterval == 0 {
		opts.FlushInterval = passiveDefaultFlushInterval
	}
	if opts.ConfigRefresh <= 0 {
		opts.ConfigRefresh = passiveDefaultConfigRefresh
	}
	if opts.TextBudgetBytes <= 0 {
		opts.TextBudgetBytes = passiveDefaultTextBudget
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	a := &PassiveAggregator{
		opts:     opts,
		ctx:      ctx,
		nodeID:   passiveNodeID(opts.NodeID),
		queue:    make(chan relaycommon.UsageObservation, opts.QueueSize),
		flushReq: make(chan chan error),
		worker:   opts.StartWorker,
		cells:    map[passiveCellKey]*passiveCell{},
	}
	a.cfg.Store(&passiveConfig{models: map[string]passiveModel{}, suite: DefaultPassiveSuite()})
	if opts.StartWorker {
		go a.run()
	}
	return a
}

// Sample decides on the request goroutine whether a reply of publicModel
// is observed: only audited models are, at the sample rate, and the prompt
// texts are wanted only for a model with a token framing.
func (a *PassiveAggregator) Sample(publicModel string) (observe, wantTexts bool) {
	cfg := a.cfg.Load()
	if !cfg.enabled {
		return false, false
	}
	m, ok := cfg.models[publicModel]
	if !ok {
		return false, false
	}
	observe = rand.Float64() < cfg.rate
	return observe, observe && m.Framing != nil
}

// tokenCheckBytes is the prompt text size an observation holds.
func tokenCheckBytes(in *relaycommon.TokenCheckInput) int64 {
	if in == nil {
		return 0
	}
	var n int64
	for _, m := range in.Messages {
		n += int64(len(m.Text))
	}
	return n
}

// Observe queues s without blocking: its prompt texts are dropped (skip
// text_budget) when they would take the texts in flight past the budget,
// and s is dropped when the queue is full. It never touches the database.
func (a *PassiveAggregator) Observe(s relaycommon.UsageObservation) {
	a.received.Add(1)
	b := tokenCheckBytes(s.TokenCheck)
	if s.TokenCheck != nil {
		if a.textInFlight.Add(b) > a.opts.TextBudgetBytes {
			a.textInFlight.Add(-b)
			s.TokenCheck, s.TokenSkip, b = nil, TokenSkipTextBudget, 0
			a.textDropped.Add(1)
		}
	}
	select {
	case a.queue <- s:
	default:
		a.dropped.Add(1)
		if b > 0 {
			a.textInFlight.Add(-b)
		}
	}
}

// Runtime returns the aggregator's counters.
func (a *PassiveAggregator) Runtime() PassiveRuntime {
	cfg := a.cfg.Load()
	return PassiveRuntime{
		Enabled: cfg.enabled, SampleRate: cfg.rate, Models: len(cfg.models),
		Received: a.received.Load(), Dropped: a.dropped.Load(), TextDropped: a.textDropped.Load(),
		Processed: a.processed.Load(), Unaudited: a.unaudited.Load(), WorkerPanics: a.workerPanics.Load(),
		FlushErrors: a.flushErrors.Load(), CellsDropped: a.cellsDropped.Load(), QueueLen: len(a.queue),
		TextInFlight: a.textInFlight.Load(), LastFlushAt: a.lastFlushAt.Load(),
	}
}

// Refresh reloads the settings and the model index now and publishes the
// configuration. It never touches the cells. A failed index build keeps
// the previous index and returns the error.
func (a *PassiveAggregator) Refresh(ctx context.Context) error {
	return a.refresh(ctx, true)
}

// refresh reloads the settings, and the model index when forced, when it
// is due, or when the feature has just been turned on.
func (a *PassiveAggregator) refresh(ctx context.Context, forceIndex bool) error {
	a.refreshMu.Lock()
	defer a.refreshMu.Unlock()
	s := operation_setting.GetFingerprintSetting()
	prev := a.cfg.Load()
	rate := s.PassiveSampleRate
	if math.IsNaN(rate) {
		rate = 0
	}
	cfg := &passiveConfig{enabled: s.Enabled, rate: min(max(rate, 0), 1), models: prev.models, suite: prev.suite}
	now := a.opts.Now()
	var err error
	if cfg.enabled && (forceIndex || !prev.enabled || a.indexAt.IsZero() || now.Sub(a.indexAt) >= passiveIndexInterval) {
		if err = ctx.Err(); err == nil {
			var models map[string]passiveModel
			var suite PassiveSuite
			var failures int
			models, suite, failures, err = buildPassiveIndex(now.Unix())
			if err == nil {
				cfg.models, cfg.suite, a.indexAt = models, suite, now
			} else {
				failures++
			}
			if failures > 0 && a.logDue(&a.indexLogAt) {
				common.SysError(common.LogText("fingerprint passive: the model index refresh had %d errors", failures))
			}
		}
	}
	a.cfg.Store(cfg)
	relaycommon.SetUsageObservationEnabled(cfg.enabled && cfg.rate > 0 && len(cfg.models) > 0)
	return err
}

// buildPassiveIndex maps the public names of the audited models to their
// model keys and token framings (dp §6.3), with the passive suite of the
// active method (the current one for a version without it). Every audited
// target is indexed; a model whose framing cannot be read is indexed
// without one and counted in failures.
func buildPassiveIndex(now int64) (map[string]passiveModel, PassiveSuite, int, error) {
	suite := DefaultPassiveSuite()
	version, err := model.GetActiveFpMethodVersion()
	if err != nil {
		return nil, suite, 0, err
	}
	if version != nil {
		def, err := LoadMethodDefinition(version)
		if err != nil {
			return nil, suite, 0, err
		}
		if def.Suite.Passive != nil {
			suite = *def.Suite.Passive
		}
	}
	targets, err := AuditedModels(now)
	if err != nil {
		return nil, suite, 0, err
	}
	models := make(map[string]passiveModel, len(targets))
	failures := 0
	for _, t := range targets {
		name := cmp.Or(t.PublicName, t.ModelKey)
		m := passiveModel{ModelKey: t.ModelKey}
		if t.BaselineID > 0 {
			framing, err := passiveModelFraming(t, suite)
			if err != nil {
				failures++
			}
			m.Framing = framing
		}
		models[name] = m
	}
	return models, suite, failures, nil
}

// passiveModelFraming is the token framing of an audited model's baseline.
func passiveModelFraming(t AuditedModel, suite PassiveSuite) (*TokenFraming, error) {
	baseline, err := model.GetFpBaseline(t.BaselineID)
	if err != nil {
		return nil, err
	}
	var data BaselineData
	if err := common.UnmarshalJsonStr(string(baseline.Data), &data); err != nil {
		return nil, err
	}
	return PassiveTokenFraming(t.ReferenceID, data, suite)
}

// logDue reports whether a rate-limited log line may be written now, and
// marks it written.
func (a *PassiveAggregator) logDue(at *atomic.Int64) bool {
	now := a.opts.Now().Unix()
	last := at.Load()
	return now-last >= passiveLogInterval && at.CompareAndSwap(last, now)
}

// run is the worker: it owns the cells.
func (a *PassiveAggregator) run() {
	_ = a.refresh(a.ctx, true)
	cfgTicker := time.NewTicker(a.opts.ConfigRefresh)
	defer cfgTicker.Stop()
	var flushC <-chan time.Time
	if a.opts.FlushInterval > 0 {
		flushTicker := time.NewTicker(a.opts.FlushInterval)
		defer flushTicker.Stop()
		flushC = flushTicker.C
	}
	for {
		select {
		case s := <-a.queue:
			a.process(s)
		case <-flushC:
			_ = a.flushCells()
		case reply := <-a.flushReq:
			a.drain()
			reply <- a.flushCells()
		case <-cfgTicker.C:
			_ = a.refresh(a.ctx, false)
		case <-a.ctx.Done():
			return
		}
	}
}

// Flush processes the queued observations and merges every cell into the
// database: through the worker when it runs, else inline on the caller.
func (a *PassiveAggregator) Flush(ctx context.Context) error {
	if !a.worker {
		a.inlineMu.Lock()
		defer a.inlineMu.Unlock()
		a.drain()
		return a.flushCells()
	}
	reply := make(chan error, 1)
	select {
	case a.flushReq <- reply:
	case <-ctx.Done():
		return ctx.Err()
	case <-a.ctx.Done():
		return a.ctx.Err()
	}
	select {
	case err := <-reply:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// drain processes every queued observation.
func (a *PassiveAggregator) drain() {
	for {
		select {
		case s := <-a.queue:
			a.process(s)
		default:
			return
		}
	}
}

// process adds one observation to its cell (dp §6.4) under a recover: a
// panic loses the sample, is counted and logged with its type only.
func (a *PassiveAggregator) process(s relaycommon.UsageObservation) {
	held := tokenCheckBytes(s.TokenCheck)
	release := func() {
		if s.TokenCheck != nil {
			for i := range s.TokenCheck.Messages {
				s.TokenCheck.Messages[i].Text = ""
			}
		}
		if held > 0 {
			a.textInFlight.Add(-held)
			held = 0
		}
	}
	defer func() {
		if p := recover(); p != nil {
			release()
			a.workerPanics.Add(1)
			if a.logDue(&a.panicLoggedAt) {
				common.SysError(common.LogText("fingerprint passive worker recovered from a panic (%T)", p))
			}
		}
	}()
	cfg := a.cfg.Load()
	m, ok := cfg.models[s.PublicModel]
	if !ok {
		release()
		a.unaudited.Add(1)
		return
	}
	key := passiveCellKey{hour: s.EndUnixMilli / 1000 / 3600 * 3600, channel: s.ChannelID, model: m.ModelKey}
	c := a.cells[key]
	if c == nil {
		c = &passiveCell{}
		a.cells[key] = c
	}
	c.counts.add(s, cfg.suite)
	switch {
	case s.TokenCheck != nil && m.Framing != nil:
		expected, skip := m.Framing.Expected(s.TokenCheck)
		release()
		if skip != "" {
			c.counts.addKey(&c.counts.TokenSkip, skip, 1, true)
			break
		}
		c.counts.NTokenChecked++
		if d := s.PromptTokens - expected; d != 0 {
			c.counts.NTokenMismatch++
			c.counts.addKey(&c.counts.TokenDelta, passiveDeltaKey(d, cfg.suite.Token.DeltaClip), 1, false)
		}
	case s.TokenCheck != nil:
		release()
	case s.TokenSkip != "":
		c.counts.addKey(&c.counts.TokenSkip, s.TokenSkip, 1, true)
	}
	a.processed.Add(1)
}

// passiveDeltaKey is the token_delta_hist key of a mismatch d: the number,
// or "lt" / "gt" beyond ±clip.
func passiveDeltaKey(d, clip int) string {
	switch {
	case d < -clip:
		return "lt"
	case d > clip:
		return "gt"
	}
	return strconv.Itoa(d)
}

// flushCells merges every cell into its row, one transaction per cell
// (dp §6.5). A failed cell is kept and merged with later samples, and
// dropped after passiveMaxCellFailures failures in a row.
func (a *PassiveAggregator) flushCells() error {
	now := a.opts.Now().Unix()
	keys := make([]passiveCellKey, 0, len(a.cells))
	for k := range a.cells {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(x, y passiveCellKey) int {
		return cmp.Or(cmp.Compare(x.hour, y.hour), cmp.Compare(x.channel, y.channel), cmp.Compare(x.model, y.model))
	})
	var firstErr error
	failed, kept, dropped := 0, 0, 0
	for _, k := range keys {
		c := a.cells[k]
		err := model.MergeFpPassiveStat(model.FpPassiveStatKey{BucketHour: k.hour, NodeId: a.nodeID, ChannelId: k.channel, ModelKey: k.model},
			func(row *model.FpPassiveStat) error {
				c.counts.mergeInto(row, a.logCorrupt)
				return nil
			}, now)
		if err == nil {
			delete(a.cells, k)
			continue
		}
		firstErr = cmp.Or(firstErr, err)
		failed++
		a.flushErrors.Add(1)
		c.failures++
		if c.failures >= passiveMaxCellFailures {
			delete(a.cells, k)
			a.cellsDropped.Add(1)
			dropped++
		} else {
			kept++
		}
	}
	if failed > 0 {
		common.SysError(common.LogText("fingerprint passive: flush of %d cells failed, %d kept, %d dropped: %s", failed, kept, dropped, firstErr.Error()))
	}
	a.lastFlushAt.Store(now)
	return firstErr
}

// logCorrupt logs a stored JSON column that could not be read and was
// replaced by the new counts.
func (a *PassiveAggregator) logCorrupt(rowID int64, column string) {
	common.SysError(common.LogText("fingerprint passive: column %s of fp_passive_stats row %d could not be read and was replaced by the new counts", column, rowID))
}

// ---------------------------------------------------------------------------
// Counts of a cell or a row
// ---------------------------------------------------------------------------

// passiveHist is one version of a histogram column: bucket counts (bucket
// i holds the values with i edges at or below them), their number, sum and
// sum of squares.
type passiveHist struct {
	C []int64 `json:"c"`
	N int64   `json:"n"`
	S float64 `json:"s"`
	Q float64 `json:"q"`
}

// passiveHists is a histogram column: one histogram per edge-set version.
type passiveHists map[string]*passiveHist

// add counts x in the histogram of version over edges.
func (h *passiveHists) add(version string, edges []float64, x float64) {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return
	}
	if *h == nil {
		*h = passiveHists{}
	}
	hist := (*h)[version]
	if hist == nil {
		hist = &passiveHist{C: make([]int64, len(edges)+1)}
		(*h)[version] = hist
	}
	hist.C[sort.Search(len(edges), func(i int) bool { return edges[i] > x })]++
	hist.N++
	hist.S += x
	hist.Q += x * x
}

// valid reports whether a decoded histogram column is consistent: counts
// not negative, each version's n the sum of its buckets, finite sums.
func (h passiveHists) valid() bool {
	for _, hist := range h {
		if hist == nil || math.IsNaN(hist.S) || math.IsInf(hist.S, 0) || math.IsNaN(hist.Q) || math.IsInf(hist.Q, 0) {
			return false
		}
		var n int64
		for _, c := range hist.C {
			if c < 0 {
				return false
			}
			n += c
		}
		if n != hist.N {
			return false
		}
	}
	return true
}

// merge adds o element-wise per version; false when a version has a
// different number of buckets (h is then partly merged).
func (h *passiveHists) merge(o passiveHists) bool {
	if *h == nil {
		*h = passiveHists{}
	}
	for version, src := range o {
		dst := (*h)[version]
		if dst == nil {
			(*h)[version] = &passiveHist{C: slices.Clone(src.C), N: src.N, S: src.S, Q: src.Q}
			continue
		}
		if len(dst.C) != len(src.C) {
			return false
		}
		for i := range src.C {
			dst.C[i] += src.C[i]
		}
		dst.N += src.N
		dst.S += src.S
		dst.Q += src.Q
	}
	return true
}

// passiveCounts are the counters and JSON columns of an fp_passive_stats
// row (dp §8.1), as a cell's delta or as the sum of rows.
type passiveCounts struct {
	N, NStream, NUsageMissing, NUsageEstimated  int64
	NTokenChecked, NTokenMismatch               int64
	NCacheEligible, NCachedNonzero              int64
	NReasoningEligible, NReasoningNonzero       int64
	TTFT, TPS, Latency, TPSNs                   passiveHists
	FinishReasons, EnvelopeClasses, UsageStates map[string]int64
	TokenDelta, TokenSkip, RequestIDClasses     map[string]int64
}

// addKey adds n to key of *m; with capped, a new key beyond
// passiveMapMaxKeys − 1 keys goes to "other".
func (c *passiveCounts) addKey(m *map[string]int64, key string, n int64, capped bool) {
	if *m == nil {
		*m = map[string]int64{}
	}
	if _, ok := (*m)[key]; !ok && capped && key != passiveMapOther && len(*m) >= passiveMapMaxKeys-1 {
		key = passiveMapOther
	}
	(*m)[key] += n
}

// add counts one observation (dp §8.1).
func (c *passiveCounts) add(s relaycommon.UsageObservation, suite PassiveSuite) {
	lat := suite.Latency
	version := lat.HistVersion
	c.N++
	if s.Stream {
		c.NStream++
	}
	switch {
	case strings.HasPrefix(s.UsageState, "missing_"):
		c.NUsageMissing++
	case s.UsageState == relaycommon.UsageStateEstimated:
		c.NUsageEstimated++
	}
	c.addKey(&c.UsageStates, s.UsageState, 1, true)
	c.addKey(&c.FinishReasons, s.Outcome, 1, true)
	mode := "n"
	if s.Stream {
		mode = "s"
	}
	c.addKey(&c.EnvelopeClasses, string(s.ClientFormat)+">"+string(s.FinalFormat)+":"+mode, 1, true)
	c.addKey(&c.RequestIDClasses, cmp.Or(s.RequestIDClass, passiveRequestIDUnset), 1, true)

	reported := s.UsageState == relaycommon.UsageStateReported
	finished := s.Outcome == relaycommon.UsageOutcomeCompleted || strings.HasPrefix(s.Outcome, relaycommon.UsageOutcomeIncompletePrefix)
	completion := s.CompletionTokens >= lat.MinCompletionTokens
	if s.Stream && s.RetryIndex == 0 && s.TTFTMillis >= 0 && finished {
		c.TTFT.add(version, lat.TTFTEdgesMs, float64(s.TTFTMillis))
		if reported && completion && s.GenMillis >= int64(lat.MinGenMillis) {
			c.TPS.add(version, lat.TPSEdges, float64(s.CompletionTokens)/float64(s.GenMillis)*1000)
		}
	}
	if s.RetryIndex == 0 && s.TotalMillis >= 0 && (finished || s.Outcome == relaycommon.UsageOutcomeNonStream) {
		c.Latency.add(version, lat.LatencyEdgesMs, float64(s.TotalMillis))
	}
	if !s.Stream && s.RetryIndex == 0 && reported && completion && s.TotalMillis >= int64(lat.MinGenMillis) {
		c.TPSNs.add(version, lat.TPSEdges, float64(s.CompletionTokens)/float64(s.TotalMillis)*1000)
	}
	if reported {
		prompt := s.PromptTokens
		if s.Semantic == "anthropic" {
			prompt += s.CacheReadTokens + s.CacheCreateTokens
		}
		if prompt >= suite.Purity.CacheMinPromptTokens {
			c.NCacheEligible++
			if s.CacheReadTokens > 0 {
				c.NCachedNonzero++
			}
		}
		if s.ReasoningRequested == relaycommon.ReasoningRequestedYes {
			c.NReasoningEligible++
			if s.ReasoningTokens > 0 {
				c.NReasoningNonzero++
			}
		}
	}
}

// passiveColumn is one JSON column of a row: its name, the stored text and
// the counts it holds.
type passiveColumn struct {
	name   string
	text   *string
	hist   *passiveHists
	counts *map[string]int64
	capped bool
}

// columns lists the JSON columns of row next to the fields of c.
func (c *passiveCounts) columns(row *model.FpPassiveStat) []passiveColumn {
	return []passiveColumn{
		{name: "ttft_hist", text: &row.TtftHist, hist: &c.TTFT},
		{name: "tps_hist", text: &row.TpsHist, hist: &c.TPS},
		{name: "latency_hist", text: &row.LatencyHist, hist: &c.Latency},
		{name: "tps_ns_hist", text: &row.TpsNsHist, hist: &c.TPSNs},
		{name: "finish_reasons", text: &row.FinishReasons, counts: &c.FinishReasons, capped: true},
		{name: "envelope_classes", text: &row.EnvelopeClasses, counts: &c.EnvelopeClasses, capped: true},
		{name: "usage_states", text: &row.UsageStates, counts: &c.UsageStates, capped: true},
		{name: "token_delta_hist", text: &row.TokenDeltaHist, counts: &c.TokenDelta},
		{name: "token_skip_reasons", text: &row.TokenSkipReasons, counts: &c.TokenSkip, capped: true},
		{name: "request_id_classes", text: &row.RequestIdClasses, counts: &c.RequestIDClasses, capped: true},
	}
}

// counters lists the counter columns of row next to the fields of c.
func (c *passiveCounts) counters(row *model.FpPassiveStat) [][2]*int64 {
	return [][2]*int64{
		{&row.N, &c.N}, {&row.NStream, &c.NStream}, {&row.NUsageMissing, &c.NUsageMissing},
		{&row.NUsageEstimated, &c.NUsageEstimated}, {&row.NTokenChecked, &c.NTokenChecked},
		{&row.NTokenMismatch, &c.NTokenMismatch}, {&row.NCacheEligible, &c.NCacheEligible},
		{&row.NCachedNonzero, &c.NCachedNonzero}, {&row.NReasoningEligible, &c.NReasoningEligible},
		{&row.NReasoningNonzero, &c.NReasoningNonzero},
	}
}

// passiveCountKeys are the keys of m in the order they are merged: sorted,
// with "other" last, so that merging a capped map into a smaller one keeps
// its named keys.
func passiveCountKeys(m map[string]int64) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		if k != passiveMapOther {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	if _, ok := m[passiveMapOther]; ok {
		keys = append(keys, passiveMapOther)
	}
	return keys
}

// validCounts reports whether a decoded count map has no negative count.
func validCounts(m map[string]int64) bool {
	for _, n := range m {
		if n < 0 {
			return false
		}
	}
	return true
}

// mergeInto adds c to row (the apply of MergeFpPassiveStat and of the
// rollup): counters add up, histograms merge per version and count maps
// per key. A stored column that cannot be read is replaced by c's counts
// and reported to corrupt with the row id and the column name. A column c
// has nothing for is left as stored.
func (c *passiveCounts) mergeInto(row *model.FpPassiveStat, corrupt func(rowID int64, column string)) {
	for _, pair := range c.counters(row) {
		*pair[0] += *pair[1]
	}
	for _, col := range c.columns(row) {
		var text []byte
		var err error
		if col.hist != nil {
			if len(*col.hist) == 0 {
				continue
			}
			merged := passiveHists{}
			if *col.text == "" || common.UnmarshalJsonStr(*col.text, &merged) != nil || !merged.valid() || !merged.merge(*col.hist) {
				if *col.text != "" && corrupt != nil {
					corrupt(row.Id, col.name)
				}
				merged = passiveHists{}
				merged.merge(*col.hist)
			}
			text, err = common.Marshal(merged)
		} else {
			if len(*col.counts) == 0 {
				continue
			}
			merged := map[string]int64{}
			if *col.text != "" && (common.UnmarshalJsonStr(*col.text, &merged) != nil || !validCounts(merged)) {
				if corrupt != nil {
					corrupt(row.Id, col.name)
				}
				merged = map[string]int64{}
			}
			if merged == nil {
				merged = map[string]int64{}
			}
			for _, k := range passiveCountKeys(*col.counts) {
				c.addKey(&merged, k, (*col.counts)[k], col.capped)
			}
			text, err = common.Marshal(merged)
		}
		if err == nil {
			*col.text = string(text)
		}
	}
}

// addRow adds a stored row to c (the detectors' sums and the rollup). A
// column that cannot be read is left out and reported to corrupt.
func (c *passiveCounts) addRow(row model.FpPassiveStat, corrupt func(rowID int64, column string)) {
	for _, pair := range c.counters(&row) {
		*pair[1] += *pair[0]
	}
	for _, col := range c.columns(&row) {
		if *col.text == "" {
			continue
		}
		if col.hist != nil {
			var stored passiveHists
			if common.UnmarshalJsonStr(*col.text, &stored) != nil || !stored.valid() {
				corrupt(row.Id, col.name)
				continue
			}
			merged := passiveHists{}
			merged.merge(*col.hist)
			if !merged.merge(stored) {
				corrupt(row.Id, col.name)
				continue
			}
			*col.hist = merged
			continue
		}
		var stored map[string]int64
		if common.UnmarshalJsonStr(*col.text, &stored) != nil || !validCounts(stored) {
			corrupt(row.Id, col.name)
			continue
		}
		for _, k := range passiveCountKeys(stored) {
			c.addKey(col.counts, k, stored[k], col.capped)
		}
	}
}
