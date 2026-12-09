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
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/stats"
	"github.com/QuantumNous/new-api/setting/operation_setting"
)

// Passive detectors, alarms and maintenance (dp §8.1, §9, §10, §11.1): the
// hourly master task sums the hourly rows of every node per (channel,
// model) over the current and reference windows, evaluates the detectors,
// turns firings into alarm episodes (confirm audits, purity flags, root
// notices), then rolls old hourly rows up into daily rows and applies the
// retention.

// Detectors (FpPassiveAlarm.Detector); the latency ones carry the metric
// after a colon.
const (
	PassiveDetectorTokenMismatch     = "token_mismatch"
	PassiveDetectorTokenOffset       = "token_offset"
	PassiveDetectorLatencyShift      = "latency_shift"
	PassiveDetectorLatencyCV         = "latency_cv"
	PassiveDetectorPromptCacheAbsent = "prompt_cache_absent"
	PassiveDetectorReasoningAbsent   = "reasoning_absent"
	PassiveDetectorUsageMissing      = "usage_missing"
)

// Purity flags passive alarms raise (FpPassiveAlarm.Flag).
const (
	PassiveFlagLatencyUnstable   = "latency_unstable"
	PassiveFlagPromptCacheAbsent = PassiveDetectorPromptCacheAbsent
	PassiveFlagReasoningAbsent   = PassiveDetectorReasoningAbsent
	PassiveFlagUsageMissing      = PassiveDetectorUsageMissing
)

// Latency metrics of the latency detector.
const (
	PassiveMetricTTFT  = "ttft"
	PassiveMetricTPS   = "tps"
	PassiveMetricTPSNs = "tps_ns"
)

const (
	// passiveStatsPage is the page size of the detectors' window read.
	passiveStatsPage = 1000
	// passiveRollupRows bounds the hourly rows one run rolls up.
	passiveRollupRows = 500
	// passiveDeleteBatch is the batch of the daily rows' retention.
	passiveDeleteBatch = 1000
	// passiveRecoveryLimit bounds the unhandled alarms one run recovers.
	passiveRecoveryLimit = 500
	// passiveConfirmDeadlineSeconds is the informational deadline of a
	// passive confirm audit.
	passiveConfirmDeadlineSeconds = 3600
	// passiveWilsonConf is the confidence of the reference rate's Wilson
	// bound of the purity detectors.
	passiveWilsonConf = 0.95
	secondsPerHour    = 3600
)

// PassiveWindowCounts are the sums of one window of a pair.
type PassiveWindowCounts struct {
	N                  int64            `json:"n"`
	Stream             int64            `json:"stream"`
	UsageMissing       int64            `json:"usage_missing"`
	UsageEstimated     int64            `json:"usage_estimated"`
	TokenChecked       int64            `json:"token_checked"`
	TokenMismatch      int64            `json:"token_mismatch"`
	CacheEligible      int64            `json:"cache_eligible"`
	CachedNonzero      int64            `json:"cached_nonzero"`
	ReasoningEligible  int64            `json:"reasoning_eligible"`
	ReasoningNonzero   int64            `json:"reasoning_nonzero"`
	UsageStates        map[string]int64 `json:"usage_states"`
	OutcomeClasses     map[string]int64 `json:"outcome_classes"`
	PathClasses        map[string]int64 `json:"path_classes"`
	TokenSkipReasons   map[string]int64 `json:"token_skip_reasons"`
	TokenDeltas        map[string]int64 `json:"token_deltas"`
	RequestIDClasses   map[string]int64 `json:"request_id_classes"`
	TTFTCount          int64            `json:"ttft_count"`
	TPSCount           int64            `json:"tps_count"`
	TPSNonStreamCount  int64            `json:"tps_ns_count"`
	LatencyCount       int64            `json:"latency_count"`
	CacheRate          float64          `json:"cache_rate"`
	ReasoningRate      float64          `json:"reasoning_rate"`
	UsageMissingRate   float64          `json:"usage_missing_rate"`
	TokenMismatchShare float64          `json:"token_mismatch_share"`
}

// PassiveTokenStat is detector 1 of a pair (dp §9.1).
type PassiveTokenStat struct {
	Checked    int64   `json:"checked"`
	Mismatched int64   `json:"mismatched"`
	P          float64 `json:"p"`
	// Delta is the most frequent mismatch key and Share its share of the
	// mismatches.
	Delta    string  `json:"delta"`
	Share    float64 `json:"share"`
	Detector string  `json:"detector"`
	Fired    bool    `json:"fired"`
}

// PassiveLatencyStat is detector 2 of a pair for one metric (dp §9.2).
type PassiveLatencyStat struct {
	Metric      string  `json:"metric"`
	Current     int64   `json:"current"`
	Reference   int64   `json:"reference"`
	Gated       bool    `json:"gated"`
	G           float64 `json:"g"`
	DF          int     `json:"df"`
	P           float64 `json:"p"`
	JSBits      float64 `json:"js_bits"`
	Groups      int     `json:"groups"`
	CVCurrent   float64 `json:"cv_current"`
	CVReference float64 `json:"cv_reference"`
	Shift       bool    `json:"shift"`
	CV          bool    `json:"cv"`
}

// PassivePurityStat is detector 3 of a pair for cache or reasoning
// disappearance (dp §9.3).
type PassivePurityStat struct {
	Detector    string  `json:"detector"`
	RefEligible int64   `json:"ref_eligible"`
	RefNonzero  int64   `json:"ref_nonzero"`
	RefLower    float64 `json:"ref_lower"`
	CurEligible int64   `json:"cur_eligible"`
	CurNonzero  int64   `json:"cur_nonzero"`
	// ZeroRunP is (1 − RefLower)^CurEligible.
	ZeroRunP float64 `json:"zero_run_p"`
	Fired    bool    `json:"fired"`
}

// PassiveUsageStat is the usage disappearance rule of a pair.
type PassiveUsageStat struct {
	N         int64   `json:"n"`
	Missing   int64   `json:"missing"`
	Estimated int64   `json:"estimated"`
	Rate      float64 `json:"rate"`
	Fired     bool    `json:"fired"`
}

// PassiveFiring is one detector firing of a pair.
type PassiveFiring struct {
	ModelKey  string         `json:"model_key"`
	ChannelID int            `json:"channel_id"`
	Detector  string         `json:"detector"`
	Flag      string         `json:"flag"`
	PValue    float64        `json:"p_value"`
	Statistic map[string]any `json:"statistic"`
}

// PassivePairSummary is every statistic of one (channel, model) pair over
// the current window C and the reference window R, below threshold too:
// the detectors and the admin summary read the same values.
type PassivePairSummary struct {
	ModelKey       string               `json:"model_key"`
	ChannelID      int                  `json:"channel_id"`
	CurrentStart   int64                `json:"current_start"`
	CurrentEnd     int64                `json:"current_end"`
	ReferenceStart int64                `json:"reference_start"`
	ReferenceEnd   int64                `json:"reference_end"`
	Current        PassiveWindowCounts  `json:"current"`
	Reference      PassiveWindowCounts  `json:"reference"`
	Token          PassiveTokenStat     `json:"token"`
	Latency        []PassiveLatencyStat `json:"latency"`
	Purity         []PassivePurityStat  `json:"purity"`
	Usage          PassiveUsageStat     `json:"usage"`
	Firings        []PassiveFiring      `json:"firings"`
}

// PassiveWindows returns the bounds of the windows at now (dp §9): with
// H the start of now's hour, C = [H − (CurrentHours−1)h, H] and R =
// [C start − ReferenceHours·h, C start − 1h], bucket starts inclusive.
func PassiveWindows(suite PassiveSuite, now int64) (cStart, cEnd, rStart, rEnd int64) {
	cEnd = now - ((now%secondsPerHour)+secondsPerHour)%secondsPerHour
	cStart = cEnd - int64(suite.CurrentHours-1)*secondsPerHour
	rEnd = cStart - secondsPerHour
	rStart = cStart - int64(suite.ReferenceHours)*secondsPerHour
	return
}

// passivePairKey is the key of a pair; the model key matches exactly.
type passivePairKey struct {
	model   string
	channel int
}

// passiveSummarizer sums rows into pairs.
type passiveSummarizer struct {
	suite                      PassiveSuite
	cStart, cEnd, rStart, rEnd int64
	pairs                      map[passivePairKey]*[2]passiveCounts
	corrupt                    int
}

func newPassiveSummarizer(suite PassiveSuite, now int64) *passiveSummarizer {
	z := &passiveSummarizer{suite: suite, pairs: map[passivePairKey]*[2]passiveCounts{}}
	z.cStart, z.cEnd, z.rStart, z.rEnd = PassiveWindows(suite, now)
	return z
}

// add sums one row into its pair's window; daily rows and rows outside
// both windows are left out.
func (z *passiveSummarizer) add(row model.FpPassiveStat) {
	if row.NodeId == model.FpPassiveDailyNode {
		return
	}
	window := 0
	switch {
	case row.BucketHour >= z.cStart && row.BucketHour <= z.cEnd:
	case row.BucketHour >= z.rStart && row.BucketHour <= z.rEnd:
		window = 1
	default:
		return
	}
	key := passivePairKey{model: row.ModelKey, channel: row.ChannelId}
	pair := z.pairs[key]
	if pair == nil {
		pair = &[2]passiveCounts{}
		z.pairs[key] = pair
	}
	pair[window].addRow(row, func(int64, string) { z.corrupt++ })
}

// SummarizePassive computes the statistics and the detector firings of
// every (channel, model) pair of rows at now (dp §9), sorted by model key
// and channel. It is pure: the detectors and the admin summary share it.
func SummarizePassive(rows []model.FpPassiveStat, suite PassiveSuite, now int64) []PassivePairSummary {
	z := newPassiveSummarizer(suite, now)
	for _, row := range rows {
		z.add(row)
	}
	return z.summaries()
}

// summaries evaluates every pair.
func (z *passiveSummarizer) summaries() []PassivePairSummary {
	keys := make([]passivePairKey, 0, len(z.pairs))
	for k := range z.pairs {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b passivePairKey) int {
		return cmp.Or(cmp.Compare(a.model, b.model), cmp.Compare(a.channel, b.channel))
	})
	out := make([]PassivePairSummary, 0, len(keys))
	for _, k := range keys {
		pair := z.pairs[k]
		out = append(out, evaluatePassivePair(k, &pair[0], &pair[1], z.suite, [4]int64{z.cStart, z.cEnd, z.rStart, z.rEnd}))
	}
	return out
}

// finite replaces NaN and infinities by 0 (JSON cannot carry them).
func finite(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

// ratio is k/n, 0 when n is 0.
func ratio(k, n int64) float64 {
	if n <= 0 {
		return 0
	}
	return float64(k) / float64(n)
}

// windowCounts are the summary sums of one window.
func windowCounts(c *passiveCounts, version string) PassiveWindowCounts {
	count := func(h passiveHists) int64 {
		if hist := h[version]; hist != nil {
			return hist.N
		}
		return 0
	}
	clone := func(m map[string]int64) map[string]int64 {
		if m == nil {
			return map[string]int64{}
		}
		return m
	}
	return PassiveWindowCounts{
		N: c.N, Stream: c.NStream, UsageMissing: c.NUsageMissing, UsageEstimated: c.NUsageEstimated,
		TokenChecked: c.NTokenChecked, TokenMismatch: c.NTokenMismatch, CacheEligible: c.NCacheEligible,
		CachedNonzero: c.NCachedNonzero, ReasoningEligible: c.NReasoningEligible, ReasoningNonzero: c.NReasoningNonzero,
		UsageStates: clone(c.UsageStates), OutcomeClasses: clone(c.FinishReasons), PathClasses: clone(c.EnvelopeClasses),
		TokenSkipReasons: clone(c.TokenSkip), TokenDeltas: clone(c.TokenDelta), RequestIDClasses: clone(c.RequestIDClasses),
		TTFTCount: count(c.TTFT), TPSCount: count(c.TPS), TPSNonStreamCount: count(c.TPSNs), LatencyCount: count(c.Latency),
		CacheRate: ratio(c.NCachedNonzero, c.NCacheEligible), ReasoningRate: ratio(c.NReasoningNonzero, c.NReasoningEligible),
		UsageMissingRate:   ratio(c.NUsageMissing+c.NUsageEstimated, c.N),
		TokenMismatchShare: ratio(c.NTokenMismatch, c.NTokenChecked),
	}
}

// passiveCV is the coefficient of variation of a histogram's values,
// sqrt((q − s²/n)/(n−1)) / (s/n); 0 when it is not defined.
func passiveCV(h *passiveHist) float64 {
	if h == nil || h.N < 2 || h.S <= 0 {
		return 0
	}
	n := float64(h.N)
	variance := max((h.Q-h.S*h.S/n)/(n-1), 0)
	return finite(math.Sqrt(variance) / (h.S / n))
}

// evaluatePassivePair applies the detectors to one pair.
func evaluatePassivePair(k passivePairKey, cur, ref *passiveCounts, suite PassiveSuite, w [4]int64) PassivePairSummary {
	version := suite.Latency.HistVersion
	sum := PassivePairSummary{ModelKey: k.model, ChannelID: k.channel, CurrentStart: w[0], CurrentEnd: w[1],
		ReferenceStart: w[2], ReferenceEnd: w[3], Current: windowCounts(cur, version), Reference: windowCounts(ref, version),
		Latency: []PassiveLatencyStat{}, Purity: []PassivePurityStat{}, Firings: []PassiveFiring{}}
	fire := func(detector, flag string, p float64, statistic map[string]any) {
		sum.Firings = append(sum.Firings, PassiveFiring{ModelKey: k.model, ChannelID: k.channel, Detector: detector, Flag: flag,
			PValue: finite(p), Statistic: statistic})
	}

	// Detector 1: tokenizer mismatch.
	tr := suite.Token
	token := PassiveTokenStat{Checked: cur.NTokenChecked, Mismatched: cur.NTokenMismatch, P: 1, Detector: PassiveDetectorTokenMismatch}
	if token.Checked > 0 {
		token.P = finite(stats.BinomialUpperTail(int(token.Checked), int(token.Mismatched), tr.P0))
	}
	var deltaTotal, top int64
	for key, n := range cur.TokenDelta {
		deltaTotal += n
		if n > top || n == top && key < token.Delta {
			token.Delta, top = key, n
		}
	}
	token.Share = ratio(top, deltaTotal)
	if token.Share >= tr.OffsetShare && token.Delta != "" && token.Delta != "lt" && token.Delta != "gt" {
		token.Detector = PassiveDetectorTokenOffset
	}
	token.Fired = token.Checked >= int64(tr.MinChecked) && token.Mismatched >= int64(tr.MinMismatches) && token.P < tr.Alpha
	if token.Fired {
		fire(token.Detector, "", token.P, map[string]any{"n": token.Checked, "k": token.Mismatched, "p0": tr.P0,
			"delta": token.Delta, "share": token.Share})
	}
	sum.Token = token

	// Detector 2: latency.
	lr := suite.Latency
	for _, m := range []struct {
		name         string
		cur, ref     passiveHists
		cvMin, ratio float64
	}{
		{PassiveMetricTTFT, cur.TTFT, ref.TTFT, lr.TTFTCVMin, lr.TTFTCVRatio},
		{PassiveMetricTPS, cur.TPS, ref.TPS, lr.TPSCVMin, lr.TPSCVRatio},
		{PassiveMetricTPSNs, cur.TPSNs, ref.TPSNs, lr.TPSCVMin, lr.TPSCVRatio},
	} {
		hc, hr := m.cur[version], m.ref[version]
		stat := PassiveLatencyStat{Metric: m.name, P: 1, CVCurrent: passiveCV(hc), CVReference: passiveCV(hr)}
		if hc != nil {
			stat.Current = hc.N
		}
		if hr != nil {
			stat.Reference = hr.N
		}
		stat.Gated = hc == nil || hr == nil || stat.Current < int64(lr.MinCurrent) || stat.Reference < int64(lr.MinReference) ||
			len(hc.C) != len(hr.C)
		if !stat.Gated {
			x, y := make([]int, len(hc.C)), make([]int, len(hr.C))
			for i := range hc.C {
				x[i], y[i] = int(hc.C[i]), int(hr.C[i])
			}
			g := stats.GTestHomogeneityPooled(x, y, lr.PoolMinExpected)
			stat.G, stat.DF, stat.P, stat.Groups = finite(g.G), g.DF, finite(g.P), len(g.X)
			if len(g.X) >= 2 {
				stat.JSBits = finite(stats.JensenShannonBits(g.X, g.Y))
			}
			stat.Shift = g.P < lr.Alpha && stat.JSBits >= lr.JSMinBits
			stat.CV = stat.CVCurrent >= max(m.cvMin, m.ratio*stat.CVReference)
			if stat.Shift {
				fire(PassiveDetectorLatencyShift+":"+m.name, PassiveFlagLatencyUnstable, stat.P, map[string]any{"metric": m.name,
					"n_cur": stat.Current, "n_ref": stat.Reference, "g": stat.G, "df": stat.DF, "js_bits": stat.JSBits, "groups": stat.Groups})
			}
			if stat.CV {
				fire(PassiveDetectorLatencyCV+":"+m.name, PassiveFlagLatencyUnstable, stat.P, map[string]any{"metric": m.name,
					"n_cur": stat.Current, "n_ref": stat.Reference, "cv_cur": stat.CVCurrent, "cv_ref": stat.CVReference})
			}
		}
		sum.Latency = append(sum.Latency, stat)
	}

	// Detector 3: cache, reasoning and usage disappearance.
	pr := suite.Purity
	for _, m := range []struct {
		detector                                 string
		refElig, refNonzero, curElig, curNonzero int64
	}{
		{PassiveDetectorPromptCacheAbsent, ref.NCacheEligible, ref.NCachedNonzero, cur.NCacheEligible, cur.NCachedNonzero},
		{PassiveDetectorReasoningAbsent, ref.NReasoningEligible, ref.NReasoningNonzero, cur.NReasoningEligible, cur.NReasoningNonzero},
	} {
		stat := PassivePurityStat{Detector: m.detector, RefEligible: m.refElig, RefNonzero: m.refNonzero,
			CurEligible: m.curElig, CurNonzero: m.curNonzero, ZeroRunP: 1}
		if m.refElig > 0 && m.refNonzero <= m.refElig {
			lo, _ := stats.Wilson(int(m.refNonzero), int(m.refElig), passiveWilsonConf)
			stat.RefLower = finite(lo)
		}
		stat.ZeroRunP = finite(math.Pow(1-stat.RefLower, float64(m.curElig)))
		stat.Fired = m.refElig >= int64(pr.MinReference) && stat.RefLower >= pr.RefMinRate &&
			m.curElig >= int64(pr.MinCurrent) && m.curNonzero == 0 && stat.ZeroRunP < pr.Alpha
		if stat.Fired {
			fire(m.detector, m.detector, stat.ZeroRunP, map[string]any{"ref_eligible": m.refElig, "ref_nonzero": m.refNonzero,
				"ref_lower": stat.RefLower, "cur_eligible": m.curElig, "cur_nonzero": m.curNonzero})
		}
		sum.Purity = append(sum.Purity, stat)
	}
	usage := PassiveUsageStat{N: cur.N, Missing: cur.NUsageMissing, Estimated: cur.NUsageEstimated,
		Rate: ratio(cur.NUsageMissing+cur.NUsageEstimated, cur.N)}
	usage.Fired = usage.N >= int64(pr.UsageMissingMin) && usage.Rate >= pr.UsageMissingRate
	if usage.Fired {
		fire(PassiveDetectorUsageMissing, PassiveFlagUsageMissing, 0, map[string]any{"n": usage.N, "missing": usage.Missing,
			"estimated": usage.Estimated, "rate": usage.Rate})
	}
	sum.Usage = usage
	return sum
}

// PassiveMaintenanceResult is the result of one fingerprint_passive run.
type PassiveMaintenanceResult struct {
	// Pairs evaluated and detector firings.
	Pairs int `json:"pairs"`
	Fired int `json:"fired"`
	// NewEpisodes counts the alarms handled for the first time (recovered
	// ones included); Confirms those that enqueued or joined a confirm.
	NewEpisodes    int `json:"new_episodes"`
	Confirms       int `json:"confirms"`
	ChannelRuns    int `json:"channel_runs"`
	StateRefreshes int `json:"state_refreshes"`
	// RolledUpRows counts the hourly rows merged into daily rows;
	// DeletedRows the daily rows and alarms the retention deleted.
	RolledUpRows int64 `json:"rolled_up_rows"`
	DeletedRows  int64 `json:"deleted_rows"`
	// FramingRunsFailed counts the stale framing runs failed as
	// interrupted.
	FramingRunsFailed int    `json:"framing_runs_failed"`
	MethodVersion     string `json:"method_version"`
}

// activePassiveSuite is the passive suite of the active method version,
// nil when no version is active or it has none.
func activePassiveSuite() (*PassiveSuite, string, error) {
	version, err := model.GetActiveFpMethodVersion()
	if err != nil || version == nil {
		return nil, "", err
	}
	def, err := LoadMethodDefinition(version)
	if err != nil {
		return nil, version.Version, err
	}
	return def.Suite.Passive, version.Version, nil
}

// RunPassiveMaintenance is the hourly passive task (dp §11.1), master only:
// when the feature is enabled and the active method has a passive suite,
// it evaluates the detectors over every node's hourly rows and handles the
// alarms (first the unexpired ones left without an action, then the new
// firings, then RefreshModelState for every model with a new flagged
// episode); it fails the stale framing runs (failStaleFramingRuns); it
// then rolls old hourly rows up into daily rows and applies the retention
// of daily rows and alarms. A failing part does not keep the later ones
// from running; the errors are returned joined. ctx is honoured between
// pairs and batches, and a cancelled ctx stops the run.
func RunPassiveMaintenance(ctx context.Context, now int64) (PassiveMaintenanceResult, error) {
	var result PassiveMaintenanceResult
	var errs []error
	s := operation_setting.GetFingerprintSetting()
	suite, version, err := activePassiveSuite()
	result.MethodVersion = version
	if err != nil {
		errs = append(errs, err)
	} else if s.Enabled && suite != nil {
		firings, pairs, err := detectPassive(ctx, *suite, now)
		if err != nil {
			errs = append(errs, err)
		} else {
			result.Pairs, result.Fired = pairs, len(firings)
			h := passiveAlarmHandler{ctx: ctx, now: now, suite: *suite, settings: s, version: version, result: &result,
				flagModels: map[string]bool{}}
			if err := h.handle(firings); err != nil {
				errs = append(errs, err)
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return result, errors.Join(append(errs, err)...)
	}
	failed, err := failStaleFramingRuns(ctx, now)
	result.FramingRunsFailed = failed
	if err != nil {
		errs = append(errs, err)
	}
	if err := ctx.Err(); err != nil {
		return result, errors.Join(append(errs, err)...)
	}
	rolled, err := rollupPassiveStats(ctx, s, now)
	result.RolledUpRows = rolled
	if err != nil {
		errs = append(errs, err)
	}
	if err := ctx.Err(); err != nil {
		return result, errors.Join(append(errs, err)...)
	}
	deleted, err := applyPassiveRetention(ctx, s, now)
	result.DeletedRows = deleted
	if err != nil {
		errs = append(errs, err)
	}
	return result, errors.Join(errs...)
}

// detectPassive reads the windows of every node's hourly rows in pages and
// returns the firings and the number of pairs.
func detectPassive(ctx context.Context, suite PassiveSuite, now int64) ([]PassiveFiring, int, error) {
	z := newPassiveSummarizer(suite, now)
	var after int64
	for {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		rows, err := model.ListFpPassiveStatsHourly(z.rStart, z.cEnd, after, passiveStatsPage)
		if err != nil {
			return nil, 0, err
		}
		for _, row := range rows {
			z.add(row)
			after = row.Id
		}
		if len(rows) < passiveStatsPage {
			break
		}
	}
	if z.corrupt > 0 {
		common.SysError(common.LogText("fingerprint passive: %d unreadable columns of fp_passive_stats were left out of the detectors", z.corrupt))
	}
	var firings []PassiveFiring
	summaries := z.summaries()
	for _, sum := range summaries {
		firings = append(firings, sum.Firings...)
	}
	return firings, len(summaries), nil
}

// passiveAlarmHandler turns firings into alarm episodes (dp §10).
type passiveAlarmHandler struct {
	ctx      context.Context
	now      int64
	suite    PassiveSuite
	settings *operation_setting.FingerprintSetting
	version  string
	result   *PassiveMaintenanceResult
	targets  map[string]AuditedModel
	// flagModels are the models with a new flagged episode.
	flagModels                  map[string]bool
	enqueueFailed, channelFails int
}

// passiveConfirmTriggering reports whether a detector's alarm asks for a
// confirm audit: the tokenizer and latency detectors; the purity ones only
// flag.
func passiveConfirmTriggering(detector string) bool {
	return strings.HasPrefix(detector, "token_") || strings.HasPrefix(detector, PassiveDetectorLatencyShift+":") ||
		strings.HasPrefix(detector, PassiveDetectorLatencyCV+":")
}

// statisticText is the JSON of an alarm's statistic.
func statisticText(statistic map[string]any) string {
	if len(statistic) == 0 {
		return "{}"
	}
	text, err := common.Marshal(statistic)
	if err != nil {
		return "{}"
	}
	return string(text)
}

// handle recovers the unexpired alarms left without an action, handles the
// firings and refreshes the state of every model with a new flagged
// episode. An alarm, firing or model that fails is left for the next run
// and does not stop the others; the errors are returned joined. Without
// the audited models no alarm is handled, and a cancelled ctx stops it.
func (h *passiveAlarmHandler) handle(firings []PassiveFiring) error {
	targets, err := AuditedModels(h.now)
	if err != nil {
		return err
	}
	h.targets = map[string]AuditedModel{}
	for _, t := range targets {
		if _, seen := h.targets[t.ModelKey]; !seen {
			h.targets[t.ModelKey] = t
		}
	}
	var errs []error
	stopped := func() error {
		if err := h.ctx.Err(); err != nil {
			return errors.Join(append(errs, err)...)
		}
		return nil
	}
	pending, err := model.ListUnhandledFpPassiveAlarms(h.now, passiveRecoveryLimit)
	if err != nil {
		errs = append(errs, err)
	}
	for i := range pending {
		if err := stopped(); err != nil {
			return err
		}
		if err := h.act(&pending[i]); err != nil {
			errs = append(errs, err)
		}
	}
	for _, f := range firings {
		if err := stopped(); err != nil {
			return err
		}
		if err := h.fire(f); err != nil {
			errs = append(errs, err)
		}
	}
	if h.enqueueFailed > 0 {
		common.SysError(common.LogText("fingerprint passive: %d confirm audits could not be enqueued", h.enqueueFailed))
	}
	if h.channelFails > 0 {
		common.SysError(common.LogText("fingerprint passive: %d channel diagnoses could not be enqueued", h.channelFails))
	}
	models := make([]string, 0, len(h.flagModels))
	for m := range h.flagModels {
		models = append(models, m)
	}
	slices.Sort(models)
	for _, m := range models {
		if err := stopped(); err != nil {
			return err
		}
		if err := RefreshModelState(h.ctx, m, h.now); err != nil {
			errs = append(errs, err)
			continue
		}
		h.result.StateRefreshes++
	}
	return errors.Join(errs...)
}

// fire records one firing: it refreshes the open alarm of its model,
// channel and detector when that one already has an action, and otherwise
// creates the alarm (or takes the open one left without an action) and
// acts on it.
func (h *passiveAlarmHandler) fire(f PassiveFiring) error {
	ttl := int64(h.suite.FlagTTLHours) * secondsPerHour
	statistic := statisticText(f.Statistic)
	open, err := model.OpenFpPassiveAlarm(f.ModelKey, f.ChannelID, f.Detector, h.now)
	if err != nil {
		return err
	}
	if open != nil && open.Action != "" {
		return model.RefreshFpPassiveAlarm(open.Id, map[string]any{"last_seen_at": h.now, "expires_at": h.now + ttl,
			"statistic": statistic, "p_value": f.PValue})
	}
	alarm := open
	if alarm == nil {
		cStart, cEnd, _, _ := PassiveWindows(h.suite, h.now)
		alarm = &model.FpPassiveAlarm{ModelKey: f.ModelKey, ChannelId: f.ChannelID, Detector: f.Detector,
			ExpiresAt: h.now + ttl, Flag: f.Flag, MethodVersion: h.version, WindowStart: cStart,
			WindowEnd: cEnd + secondsPerHour, PValue: f.PValue, Statistic: statistic, CreatedAt: h.now, LastSeenAt: h.now}
		if err := model.CreateFpPassiveAlarm(alarm); err != nil {
			return err
		}
	}
	return h.act(alarm)
}

// act decides and records the action of an alarm with an empty action: a
// new episode or one a crashed run left. The action is written last, so a
// crash before it leaves the alarm to the next run.
func (h *passiveAlarmHandler) act(alarm *model.FpPassiveAlarm) error {
	action, runID := model.FpPassiveActionFlagOnly, int64(0)
	if passiveConfirmTriggering(alarm.Detector) {
		t, ok := h.targets[alarm.ModelKey]
		switch {
		case !ok || t.BaselineID == 0 || t.BaselineStale:
			action = model.FpPassiveActionBaselineStale
		case t.Skip != "":
			action = model.FpPassiveActionTargetSkipped
			statistic := map[string]any{}
			if alarm.Statistic != "" {
				_ = common.UnmarshalJsonStr(alarm.Statistic, &statistic)
			}
			statistic["skip"] = t.Skip
			if err := model.RefreshFpPassiveAlarm(alarm.Id, map[string]any{"statistic": statisticText(statistic)}); err != nil {
				return err
			}
		default:
			last, err := model.LastFpPassiveConfirm(alarm.ModelKey)
			if err != nil {
				return err
			}
			confirms, err := model.CountFpPassiveConfirmsSince(BudgetDayStart(h.now))
			if err != nil {
				return err
			}
			switch {
			case last != nil && last.CreatedAt > h.now-int64(h.suite.AlarmCooldownHours)*secondsPerHour:
				action = model.FpPassiveActionCooldown
			case confirms >= int64(h.settings.PassiveConfirmsPerDay):
				action = model.FpPassiveActionCapped
			default:
				id, created, err := EnqueueConfirmAudit(ConfirmRequest{ModelKey: alarm.ModelKey, Trigger: model.FpTriggerPassive,
					TriggerRef: "fp_passive_alarms:" + strconv.FormatInt(alarm.Id, 10), Deadline: h.now + passiveConfirmDeadlineSeconds})
				switch {
				case err != nil:
					action = model.FpPassiveActionEnqueueFailed
					h.enqueueFailed++
				case created:
					action, runID = model.FpPassiveActionConfirmEnqueued, id
				default:
					action, runID = model.FpPassiveActionConfirmJoined, id
				}
				if err == nil {
					h.result.Confirms++
					if h.settings.PassiveChannelDiagnosis {
						ids, err := EnqueueChannelDiagnosis(ChannelDiagRequest{ModelKey: alarm.ModelKey, Trigger: model.FpTriggerPassive,
							ChannelIDs: []int{alarm.ChannelId}})
						if err != nil {
							h.channelFails++
						}
						h.result.ChannelRuns += len(ids)
					}
				}
			}
		}
	}
	if err := model.SetFpPassiveAlarmAction(alarm.Id, action, runID); err != nil {
		return err
	}
	h.result.NewEpisodes++
	if alarm.Flag != "" {
		h.flagModels[alarm.ModelKey] = true
	}
	common.SysLog(common.LogText("fingerprint passive alarm %d: model %s channel %d detector %s action %s",
		alarm.Id, alarm.ModelKey, alarm.ChannelId, alarm.Detector, action))
	if _, err := NotifyRoot(NoticePassiveAlarm, alarm.ModelKey+"/"+alarm.Detector,
		map[string]any{"Model": alarm.ModelKey, "Detector": alarm.Detector, "Action": action}); err != nil {
		common.SysError(common.LogText("fingerprint passive alarm %d: the root notice failed: %v", alarm.Id, err))
	}
	return nil
}

// rollupPassiveStats merges up to passiveRollupRows hourly rows of whole
// days older than passive_hourly_retention_days into daily rows, one
// transaction per (day, channel, model) (dp §8.1), and returns how many it
// merged.
func rollupPassiveStats(ctx context.Context, s *operation_setting.FingerprintSetting, now int64) (int64, error) {
	days := min(s.PassiveHourlyRetentionDays, s.PassiveRetentionDays)
	if days < 1 {
		return 0, nil
	}
	cut := BudgetDayStart(now - int64(days)*secondsPerDay)
	rows, err := model.ListFpPassiveStatsHourlyBefore(cut, passiveRollupRows)
	if err != nil || len(rows) == 0 {
		return 0, err
	}
	type group struct {
		key model.FpPassiveStatKey
		ids []int64
	}
	var groups []*group
	index := map[model.FpPassiveStatKey]*group{}
	for _, row := range rows {
		key := model.FpPassiveStatKey{BucketHour: BudgetDayStart(row.BucketHour), NodeId: model.FpPassiveDailyNode,
			ChannelId: row.ChannelId, ModelKey: row.ModelKey}
		g := index[key]
		if g == nil {
			g = &group{key: key}
			index[key] = g
			groups = append(groups, g)
		}
		g.ids = append(g.ids, row.Id)
	}
	var rolled int64
	corrupt := func(rowID int64, column string) {
		common.SysError(common.LogText("fingerprint passive: column %s of fp_passive_stats row %d could not be read and was left out of the rollup", column, rowID))
	}
	for _, g := range groups {
		if err := ctx.Err(); err != nil {
			return rolled, err
		}
		n, err := model.RollupFpPassiveStats(g.key, g.ids, func(daily *model.FpPassiveStat, sources []model.FpPassiveStat) error {
			var sum passiveCounts
			for _, src := range sources {
				sum.addRow(src, corrupt)
			}
			sum.mergeInto(daily, corrupt)
			return nil
		}, now)
		rolled += n
		if err != nil {
			return rolled, err
		}
	}
	return rolled, nil
}

// applyPassiveRetention deletes the daily rows older than
// passive_retention_days in batches, and the alarms last seen before that,
// and returns how many rows it deleted.
func applyPassiveRetention(ctx context.Context, s *operation_setting.FingerprintSetting, now int64) (int64, error) {
	if s.PassiveRetentionDays < 1 {
		return 0, nil
	}
	cut := now - int64(s.PassiveRetentionDays)*secondsPerDay
	var deleted int64
	for {
		if err := ctx.Err(); err != nil {
			return deleted, err
		}
		n, err := model.DeleteFpPassiveDailyStatsBefore(cut, passiveDeleteBatch)
		deleted += n
		if err != nil {
			return deleted, err
		}
		if n < passiveDeleteBatch {
			break
		}
	}
	n, err := model.DeleteFpPassiveAlarmsBefore(cut)
	return deleted + n, err
}
