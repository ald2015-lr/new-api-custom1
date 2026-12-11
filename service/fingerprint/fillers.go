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
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/stats"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"gorm.io/gorm"
)

// The fillers of an audit (spec §7.1): unscored everyday requests from the
// sealed filler corpora, sent through the run's executor among its probes
// and charged to its e2e budget; their answers are discarded. This file
// holds the corpus source, the filler request and its output limit, and
// the maintenance of the corpora.

// Reasons a run records about its fillers ("fillers: <reason>" in its
// record notes). The last four send the fillers_unavailable notice.
const (
	FillersSourceOff         = "source_off"
	FillersRatioZero         = "ratio_zero"
	FillersNoActiveCorpus    = "no_active_corpus"
	FillersPinnedUnavailable = "pinned_corpus_unavailable"
	FillersCorpusExhausted   = "corpus_exhausted"
	FillersCorpusShort       = "corpus_short"
)

// fillerShortage reports whether reason is a shortage of filler items,
// which root is told about.
func fillerShortage(reason string) bool {
	return slices.Contains([]string{FillersNoActiveCorpus, FillersPinnedUnavailable, FillersCorpusExhausted, FillersCorpusShort}, reason)
}

// Filler maintenance: a corpus with fewer items left, or fewer days of
// use, gets filler_corpus_low; one wipe step deletes at most
// fillerWipeBatches batches of fillerWipeBatch items.
const (
	fillerLowItems     = 500
	fillerLowDays      = 3
	fillerWipeBatch    = 1000
	fillerWipeBatches  = 20
	fillerInputDefault = 300
	fillerOutputMean   = 400
)

// FillerItem is one opened filler item: its language, the system line it is
// sent with ("" for none) and the message.
type FillerItem struct {
	Lang   string `json:"l"`
	System string `json:"s"`
	Text   string `json:"u"`
}

// FillerSlot is one filler a plan places: the item's probe id
// ("<corpus_id>#<idx>") and the output limit it is sent with.
type FillerSlot struct {
	ProbeID   string
	MaxTokens int
}

// FillerProbeID is the probe id of item idx of a corpus.
func FillerProbeID(corpusID string, idx int) string {
	return corpusID + "#" + strconv.Itoa(idx)
}

// parseFillerProbeID splits a filler probe id.
func parseFillerProbeID(probeID string) (string, int, bool) {
	corpusID, idxText, ok := strings.Cut(probeID, "#")
	idx, err := strconv.Atoi(idxText)
	return corpusID, idx, ok && corpusID != "" && err == nil && idx >= 0 && strconv.Itoa(idx) == idxText
}

// errFillerRaced reports that a corpus cursor moved between the read and the
// take of a run start; the run stays pending for the next tick.
var errFillerRaced = errors.New("fingerprint: a filler corpus cursor moved while the run was starting")

// FillerSource supplies the fillers of the audits.
type FillerSource interface {
	// Reserve takes n unused items in tx, the run's start transaction: from
	// the active corpus pinned, or, when pinned is "", from every active
	// corpus, split at random by r weighted by the items left. Each item is
	// taken once; a run that never sends one burns it. It returns the probe
	// ids taken and, when fewer than n, why.
	Reserve(tx *gorm.DB, n int, pinned string, r stats.Rand) ([]string, string, error)
	// Load opens the items ids of a run; an id whose item was wiped is left
	// out.
	Load(ids []string) (map[string]FillerItem, error)
}

// corpusFillers is the FillerSource of the sealed filler corpora.
type corpusFillers struct{}

// CorpusFillers is the filler source of production: the active filler
// corpora (fp_filler_corpora and fp_filler_items).
func CorpusFillers() FillerSource { return corpusFillers{} }

// Reserve implements FillerSource: a plain read of the active corpora, a
// split of n by items left, then, in ascending id order, each chosen corpus
// row locked and its cursor moved by a conditional update. A cursor that
// moved meanwhile returns errFillerRaced, which leaves the run pending.
func (corpusFillers) Reserve(tx *gorm.DB, n int, pinned string, r stats.Rand) ([]string, string, error) {
	if n <= 0 {
		return nil, "", nil
	}
	corpora, err := model.ListActiveFpFillerCorporaTx(tx)
	if err != nil {
		return nil, "", err
	}
	if len(corpora) == 0 && pinned == "" {
		return nil, FillersNoActiveCorpus, nil
	}
	if pinned != "" {
		corpora = slices.DeleteFunc(corpora, func(c model.FpFillerCorpus) bool { return c.CorpusId != pinned })
		if len(corpora) == 0 {
			return nil, FillersPinnedUnavailable, nil
		}
	}
	left := make([]int, len(corpora))
	total := 0
	for i, c := range corpora {
		left[i] = max(c.ItemCount-c.NextIndex, 0)
		total += left[i]
	}
	if total == 0 {
		return nil, FillersCorpusExhausted, nil
	}
	take := make([]int, len(corpora))
	for range min(n, total) {
		pick := r.IntN(total)
		for i := range corpora {
			if pick < left[i]-take[i] {
				take[i]++
				break
			}
			pick -= left[i] - take[i]
		}
		total--
	}
	var ids []string
	for i, c := range corpora {
		if take[i] == 0 {
			continue
		}
		locked, err := model.LockFpFillerCorpusTx(tx, c.Id)
		if err != nil {
			return nil, "", err
		}
		k := min(take[i], locked.ItemCount-locked.NextIndex)
		if locked.Status != model.FpFillerStatusActive || k <= 0 {
			continue
		}
		taken, err := model.TakeFpFillerItemsTx(tx, locked.Id, locked.NextIndex, k)
		if err != nil {
			return nil, "", err
		}
		if !taken {
			return nil, "", errFillerRaced
		}
		for idx := locked.NextIndex; idx < locked.NextIndex+k; idx++ {
			ids = append(ids, FillerProbeID(locked.CorpusId, idx))
		}
	}
	switch {
	case len(ids) == 0:
		return nil, FillersCorpusExhausted, nil
	case len(ids) < n:
		return ids, FillersCorpusShort, nil
	}
	return ids, "", nil
}

// Load implements FillerSource: it reads and opens the items of each corpus
// the ids name.
func (corpusFillers) Load(ids []string) (map[string]FillerItem, error) {
	byCorpus := map[string][]int{}
	for _, id := range ids {
		corpusID, idx, ok := parseFillerProbeID(id)
		if !ok {
			return nil, &storedDataError{fmt.Errorf("fingerprint: %q is not a filler probe id", id)}
		}
		byCorpus[corpusID] = append(byCorpus[corpusID], idx)
	}
	items := map[string]FillerItem{}
	for _, corpusID := range slices.Sorted(maps.Keys(byCorpus)) {
		rows, err := model.LoadFpFillerItems(corpusID, byCorpus[corpusID])
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			item, err := openFillerItem(row)
			if err != nil {
				return nil, err
			}
			items[FillerProbeID(corpusID, row.Idx)] = item
		}
	}
	return items, nil
}

// openFillerItem decrypts one stored item.
func openFillerItem(row model.FpFillerItem) (FillerItem, error) {
	plain, err := Open(row.Content)
	if err != nil {
		return FillerItem{}, err
	}
	var item FillerItem
	if err := common.Unmarshal(plain, &item); err != nil {
		return FillerItem{}, &storedDataError{fmt.Errorf("fingerprint: decode filler item %d of %s: %w", row.Idx, row.CorpusId, err)}
	}
	return item, nil
}

// FillerCount is the number of fillers of a plan with probeSlots probe
// requests: round(ratio × probeSlots), 0 for a ratio that is not positive.
func FillerCount(ratio float64, probeSlots int) int {
	if !(ratio > 0) || math.IsInf(ratio, 0) || probeSlots <= 0 {
		return 0
	}
	return int(math.Round(ratio * float64(probeSlots)))
}

// FillerRequest is the request of a filler: the run's audited protocol,
// model and parameter profile, the item's system line and message, the
// planned output limit and stream flag. Everything but the messages and
// max_tokens is what a probe of the run sends.
func FillerRequest(spec AuditRequestSpec, item FillerItem, maxTokens int, stream bool) ProbeRequest {
	var messages []ProbeMessage
	if item.System != "" {
		messages = append(messages, ProbeMessage{Role: RoleSystem, Content: item.System})
	}
	messages = append(messages, ProbeMessage{Role: RoleUser, Content: item.Text})
	return ProbeRequest{Protocol: spec.Protocol, Model: spec.Model, Messages: messages, MaxTokens: maxTokens, Params: cloneParams(spec.Params), Stream: stream}
}

// FillerLayerCounts are the audited probe requests of a plan per layer:
// the L1 strings, the KBF and FC requests, the LINEUP turns without the
// spares and the L0 check.
type FillerLayerCounts struct {
	L1, KBF, FC, Lineup, L0 int
}

// total is the number of probe requests.
func (c FillerLayerCounts) total() int { return c.L1 + c.KBF + c.FC + c.Lineup + c.L0 }

// copyable is the number of probe requests a filler can pass for: those
// sent with the run's audited protocol and no tool, every one but the L0
// check, which is a Responses request with a tool.
func (c FillerLayerCounts) copyable() int { return c.L1 + c.KBF + c.FC + c.Lineup }

// FillerLimits draws the output limits of n fillers: each the max_tokens of
// a probe request of the same plan that a filler can pass for (copyable),
// drawn uniformly (a layer with probability count/copyable, in the order
// L1, KBF, FC, LINEUP), at most limitCap. L1 requests take limits.FC, KBF
// limits.KBF, FC limits.FC and LINEUP limits.Lineup. The L0 check's limit
// is never drawn: a filler sent with it would be the only request of the
// audited protocol with that limit. So a filler's max_tokens tells nothing
// about filler versus probe.
func FillerLimits(counts FillerLayerCounts, limits OutputLimits, limitCap, n int, r stats.Rand) []int {
	total := counts.copyable()
	if n <= 0 || total <= 0 {
		return nil
	}
	layers := []struct {
		count, limit int
	}{{counts.L1, limits.FC}, {counts.KBF, limits.KBF}, {counts.FC, limits.FC}, {counts.Lineup, limits.Lineup}}
	out := make([]int, n)
	for i := range out {
		x := r.Float64() * float64(total)
		// The last layer with requests takes a draw that rounding put past
		// the end.
		limit := 0
		for _, l := range layers {
			if l.count <= 0 {
				continue
			}
			limit = l.limit
			if x < float64(l.count) {
				break
			}
			x -= float64(l.count)
		}
		out[i] = min(max(limit, 1), limitCap)
	}
	return out
}

// fillerMeanLimit is the count-weighted mean output limit of the probe
// requests a filler can pass for, at most limitCap: the output limit of a
// nominal filler slot.
func fillerMeanLimit(counts FillerLayerCounts, limits OutputLimits, limitCap int) int {
	total := counts.copyable()
	if total <= 0 {
		return 0
	}
	sum := counts.L1*limits.FC + counts.KBF*limits.KBF + counts.FC*limits.FC + counts.Lineup*limits.Lineup
	return min(int(math.Round(float64(sum)/float64(total))), limitCap)
}

// fillersUsable reports whether audits under def would send fillers now:
// the method has a filler rule, the source is the corpora, the ratio is
// positive, and an active corpus (the pinned one, when one is) has items
// left. It also returns the items left.
func fillersUsable(def MethodDefinition, s *operation_setting.FingerprintSetting) (bool, int, error) {
	left, err := fillerItemsLeft(s.FillerCorpusVersion)
	if err != nil {
		return false, 0, err
	}
	ok := def.Suite.Audit != nil && def.Suite.Audit.FillerRule != nil && s.FillerSource == operation_setting.FingerprintFillerSourceCorpus &&
		s.FillerRatio > 0 && left > 0
	return ok, left, nil
}

// fillerItemsLeft counts the unused items of the active corpora, of the
// pinned one only when pinned is set.
func fillerItemsLeft(pinned string) (int, error) {
	corpora, err := model.ListActiveFpFillerCorporaTx(model.DB)
	if err != nil {
		return 0, err
	}
	left := 0
	for _, c := range corpora {
		if pinned == "" || c.CorpusId == pinned {
			left += max(c.ItemCount-c.NextIndex, 0)
		}
	}
	return left, nil
}

// fillerMaintenanceNotices is the filler step of the maintenance notices:
// it retires the used-up corpora, wipes the items of retired and discarded
// corpora once no unfinished run holds an unsent filler of theirs and the
// sealed working state of their generation run once it no longer runs
// (wipeFillerRecipeTx), and sends filler_review_pending and
// filler_corpus_low.
func fillerMaintenanceNotices(m *maintenance) {
	corpora, err := model.ListFpFillerCorpora()
	if err != nil {
		m.fail(err)
		return
	}
	for _, c := range corpora {
		if m.ctx.Err() != nil {
			return
		}
		switch c.Status {
		case model.FpFillerStatusActive:
			if c.NextIndex >= c.ItemCount {
				_, err := retireFillerCorpus(c.CorpusId, []string{model.FpFillerStatusActive}, m.now)
				m.fail(err)
			}
		case model.FpFillerStatusRetired, model.FpFillerStatusDiscarded:
			m.fail(wipeFillerCorpus(c.CorpusId))
			m.fail(wipeFillerRecipeTx(model.DB, c.CorpusId))
		}
	}
	reviews, err := fillerReviewsPending()
	m.fail(err)
	if reviews > 0 {
		m.notify(NoticeFillerReviewPending, "fillers_review", map[string]any{"Count": reviews})
	}
	if m.s.FillerSource != operation_setting.FingerprintFillerSourceCorpus || !(m.s.FillerRatio > 0) {
		return
	}
	def, err := activeAuditMethod(model.DB)
	if err != nil || def.Suite.Audit.FillerRule == nil {
		return
	}
	perDay, err := fillersPerDay(def, m.s)
	if err != nil {
		m.fail(err)
		return
	}
	active, err := model.ListActiveFpFillerCorporaTx(model.DB)
	if err != nil {
		m.fail(err)
		return
	}
	pinned := m.s.FillerCorpusVersion
	total := 0
	for _, c := range active {
		if pinned == "" || c.CorpusId == pinned {
			total += c.ItemCount - c.NextIndex
		}
	}
	for _, c := range active {
		if pinned != "" && c.CorpusId != pinned {
			continue
		}
		left := c.ItemCount - c.NextIndex
		// The corpora share the use in proportion to their items left, so
		// each lasts as long as all of them together.
		days := math.MaxInt32
		if perDay > 0 {
			days = int(float64(total) / perDay)
		}
		if left < fillerLowItems || days < fillerLowDays {
			m.notify(NoticeFillerCorpusLow, "filler_corpus:"+c.CorpusId, map[string]any{"Corpus": c.CorpusId, "Left": left, "Days": days})
		}
	}
}

// fillersPerDay is the expected number of fillers the scheduled audits send
// per day: over the enabled targets with a baseline, the audit rate (audits
// per day at N = 1, else 1/N) times the fillers of one nominal audit.
func fillersPerDay(def MethodDefinition, s *operation_setting.FingerprintSetting) (float64, error) {
	targets, err := model.ListFpAuditTargets(true)
	if err != nil {
		return 0, err
	}
	perDay := 0.0
	for _, target := range targets {
		baseline, data, err := SelectAuditBaseline(target.BaselineKey())
		if err != nil {
			return 0, err
		}
		if baseline == nil {
			continue
		}
		perDay += auditRate(def, s, &target) * float64(FillerCount(s.FillerRatio, nominalProbeCounts(def, data).total()))
	}
	return perDay, nil
}

// retireFillerCorpus retires corpus corpusID from one of the statuses from
// at now and wipes the sealed working state of its generation run. It
// reports whether it retired it.
func retireFillerCorpus(corpusID string, from []string, now int64) (bool, error) {
	retired := false
	err := model.DB.Transaction(func(tx *gorm.DB) error {
		var err error
		retired, err = model.SetFpFillerCorpusStatusTx(tx, corpusID, from, model.FpFillerStatusRetired, map[string]any{"retired_at": now})
		if err != nil || !retired {
			return err
		}
		return wipeFillerRecipeTx(tx, corpusID)
	})
	if err == nil && retired {
		common.SysLog(common.LogText("fingerprint filler corpus %s retired", corpusID))
	}
	return retired, err
}

// wipeFillerRecipeTx empties the sealed working state (the topic list) of
// the run that generated corpus corpusID, unless that run is running: it
// would write the state back at its next step. The maintenance repeats the
// wipe for retired and discarded corpora until it holds.
func wipeFillerRecipeTx(tx *gorm.DB, corpusID string) error {
	var c model.FpFillerCorpus
	if err := tx.Where("corpus_id = ?", corpusID).First(&c).Error; err != nil {
		return err
	}
	if c.RunId <= 0 {
		return nil
	}
	return tx.Model(&model.FpRun{}).Where("id = ? AND kind = ? AND status <> ? AND layer_results <> ?", c.RunId, model.FpRunKindFillerPool,
		model.FpRunStatusRunning, "").Update("layer_results", "").Error
}

// wipeFillerCorpus deletes the items of a retired or discarded corpus once
// no pending or running run holds an unsent filler row of it.
func wipeFillerCorpus(corpusID string) error {
	stored, err := model.CountFpFillerItems(corpusID)
	if err != nil || stored == 0 {
		return err
	}
	unsent, err := model.CountFpUnsentFillerRows(corpusID)
	if err != nil || unsent > 0 {
		return err
	}
	deleted := int64(0)
	for range fillerWipeBatches {
		n, err := model.DeleteFpFillerItems(corpusID, fillerWipeBatch)
		if err != nil {
			return err
		}
		deleted += n
		if n < fillerWipeBatch {
			break
		}
	}
	common.SysLog(common.LogText("fingerprint filler corpus %s: %d items wiped", corpusID, deleted))
	return nil
}
