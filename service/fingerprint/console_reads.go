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
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/quickcheck"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"gorm.io/gorm"
)

// The console's batched reads. Several app nodes share one remote database,
// where every statement is a round trip of tens of milliseconds, so the
// console reads never issue one statement per site name: consoleSnapshot
// loads what every console view needs in a fixed number of statements, and
// the views (audited models, overview, budgets, readiness, bulk add) are
// computed from it in memory. Heavy answers are cached per node for a few
// seconds; this node's writes drop the caches (InvalidateConsoleCaches) and
// a request with ?fresh=1 recomputes.

const (
	// consoleCacheTTL is how long the overview, the target budgets and the
	// audit target views are served from cache.
	consoleCacheTTL int64 = 10
	// baselineDataCacheSize bounds the decoded baseline data kept by id.
	baselineDataCacheSize = 256
	// quickCheckLatestDays is how far back the console reads quick checks.
	quickCheckLatestDays = 30
)

// consoleSnapshotOptions picks the optional parts of a snapshot.
type consoleSnapshotOptions struct {
	// targets, when not nil, are the targets to read instead of every
	// stored one (a readiness check of one or a few targets).
	targets []model.FpAuditTarget
	// statuses loads the model statuses (fp_model_status).
	statuses bool
	// quick loads the latest finished quick check per target, path and
	// channel of the last 30 days.
	quick bool
	// audit loads what the planner's view needs besides the baselines: the
	// KBF and FC batches of the baseline keys and, when a picked baseline
	// was measured under another method version, the method versions.
	audit bool
	// committed also loads the committed batches of the baseline keys
	// (bank_waiting_anchor); it implies audit.
	committed bool
}

// consoleSnapshot is what the console reads need, loaded in this fixed
// order: the audit targets; the active method (and the method versions only
// when a picked baseline was measured under another); the active and stale
// baselines of every baseline key without their data; the data of the
// baselines picked per key (decoded once and cached by id); the active
// audit accounts; the references of the picked baselines and their
// discriminators, and the channels of the channel-backed ones; the KBF and
// FC batch metadata of every baseline key; and, as asked, the model
// statuses and the latest quick checks.
type consoleSnapshot struct {
	now      int64
	targets  []model.FpAuditTarget
	def      MethodDefinition
	defErr   error
	versions []model.FpMethodVersion
	// picked is the audit baseline of a baseline key (auditBaseline), data
	// its decoded data.
	picked    map[string]*model.FpBaseline
	data      map[int64]BaselineData
	accounts  map[string]*model.FpAuditAccount
	refs      map[int64]*model.FpReference
	channels  map[int]*model.Channel
	batches   map[string]model.FpProbeBatch
	committed map[int64]bool
	statuses  []model.FpModelStatus
	quick     []model.FpQuickCheck
}

// baselineDataCache holds decoded baseline data by baseline id. Only
// active and stale baselines are cached: a baseline's data is written while
// it is building and never after (later writers change its status only, and
// a derivation creates a new id), so an id's data cannot change once
// cached.
var baselineDataCache struct {
	sync.Mutex
	order []int64
	data  map[int64]BaselineData
}

func cachedBaselineData(id int64) (BaselineData, bool) {
	baselineDataCache.Lock()
	defer baselineDataCache.Unlock()
	data, ok := baselineDataCache.data[id]
	return data, ok
}

// ResetBaselineDataCache drops the decoded baseline data. The cache is per
// process and a new database numbers its baselines from 1 again, so a test
// that switches the database calls it.
func ResetBaselineDataCache() {
	baselineDataCache.Lock()
	baselineDataCache.data, baselineDataCache.order = nil, nil
	baselineDataCache.Unlock()
}

func storeBaselineData(id int64, data BaselineData) {
	baselineDataCache.Lock()
	defer baselineDataCache.Unlock()
	if baselineDataCache.data == nil {
		baselineDataCache.data = map[int64]BaselineData{}
	}
	if _, ok := baselineDataCache.data[id]; ok {
		return
	}
	baselineDataCache.data[id] = data
	baselineDataCache.order = append(baselineDataCache.order, id)
	for len(baselineDataCache.order) > baselineDataCacheSize {
		delete(baselineDataCache.data, baselineDataCache.order[0])
		baselineDataCache.order = baselineDataCache.order[1:]
	}
}

// loadConsoleSnapshot reads a snapshot at now with db.
func loadConsoleSnapshot(db *gorm.DB, now int64, opts consoleSnapshotOptions) (*consoleSnapshot, error) {
	s := &consoleSnapshot{now: now, picked: map[string]*model.FpBaseline{}, data: map[int64]BaselineData{},
		accounts: map[string]*model.FpAuditAccount{}, refs: map[int64]*model.FpReference{},
		channels: map[int]*model.Channel{}, batches: map[string]model.FpProbeBatch{}, committed: map[int64]bool{}}
	// 1. The audit targets.
	if opts.targets != nil {
		s.targets = opts.targets
	} else {
		targets, err := model.ListFpAuditTargetsTx(db, false)
		if err != nil {
			return nil, err
		}
		s.targets = targets
	}
	// 2. The active method.
	s.def, s.defErr = activeAuditMethod(db)
	if s.defErr != nil && !errors.Is(s.defErr, ErrAuditIncompatible) {
		return nil, s.defErr
	}
	// 3. The active and stale baselines of every baseline key, without data.
	keys := make([]string, 0, len(s.targets))
	for i := range s.targets {
		keys = append(keys, s.targets[i].BaselineKey())
	}
	metas, err := model.ListFpBaselinesMetaByKeysTx(db, keys,
		[]string{model.FpBaselineStatusActive, model.FpBaselineStatusStale})
	if err != nil {
		return nil, err
	}
	byKey := map[string][]model.FpBaseline{}
	for _, b := range metas {
		byKey[b.ModelKey] = append(byKey[b.ModelKey], b)
	}
	for key, candidates := range byKey {
		if picked := auditBaseline(candidates); picked != nil {
			s.picked[key] = picked
		}
	}
	// 4. The data of the picked baselines not decoded yet.
	var missing []int64
	for _, b := range s.picked {
		if data, ok := cachedBaselineData(b.Id); ok {
			s.data[b.Id] = data
		} else {
			missing = append(missing, b.Id)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		texts, err := model.GetFpBaselineDataByIDsTx(db, missing)
		if err != nil {
			return nil, err
		}
		for _, id := range missing {
			var data BaselineData
			if err := common.UnmarshalJsonStr(string(texts[id]), &data); err != nil {
				return nil, &storedDataError{fmt.Errorf("fingerprint: decode baseline %d: %w", id, err)}
			}
			s.data[id] = data
			storeBaselineData(id, data)
		}
	}
	// The method versions, when a picked baseline was measured under
	// another version than the active one.
	opts.audit = opts.audit || opts.committed
	if opts.audit && s.defErr == nil {
		for _, data := range s.data {
			if data.MethodVersion != s.def.Version {
				if s.versions, err = model.ListFpMethodVersionsTx(db, false); err != nil {
					return nil, err
				}
				break
			}
		}
	}
	// 5. The active audit accounts.
	accounts, err := model.ListActiveFpAuditAccountsTx(db)
	if err != nil {
		return nil, err
	}
	for i := range accounts {
		s.accounts[accounts[i].AccountGroup] = &accounts[i]
	}
	// 6. The references of the picked baselines and their discriminators,
	// and the channels of the channel-backed ones.
	var refIDs []int64
	for _, b := range s.picked {
		refIDs = append(refIDs, b.ReferenceId)
		for _, d := range s.data[b.Id].Discriminators {
			refIDs = append(refIDs, d.ReferenceID)
		}
	}
	if len(refIDs) > 0 {
		slices.Sort(refIDs)
		refs, err := model.GetFpReferencesByIDs(slices.Compact(refIDs))
		if err != nil {
			return nil, err
		}
		var channelIDs []int
		for i := range refs {
			s.refs[refs[i].Id] = &refs[i]
			if refs[i].ChannelId > 0 {
				channelIDs = append(channelIDs, refs[i].ChannelId)
			}
		}
		if err := s.loadChannels(channelIDs); err != nil {
			return nil, err
		}
	}
	// 7. The KBF and FC batches of every baseline key (metadata only).
	statuses := []string{model.FpBatchStatusActive}
	if opts.committed {
		statuses = append(statuses, model.FpBatchStatusCommitted)
	}
	pickedKeys := make([]string, 0, len(s.picked))
	for key := range s.picked {
		pickedKeys = append(pickedKeys, key)
	}
	if opts.audit && len(pickedKeys) > 0 {
		slices.Sort(pickedKeys)
		batches, err := model.ListFpProbeBatchesByKeysTx(db, pickedKeys, []string{LayerKBF, LayerFC}, statuses)
		if err != nil {
			return nil, err
		}
		for _, b := range batches {
			if b.Status == model.FpBatchStatusCommitted {
				s.committed[b.BaselineId] = true
				continue
			}
			s.batches[b.BatchId] = b
		}
	}
	// 8. The model statuses.
	if opts.statuses {
		if s.statuses, err = model.ListFpModelStatuses(); err != nil {
			return nil, err
		}
	}
	// 9. The latest quick checks.
	if opts.quick {
		ids, err := model.ListLatestFpQuickCheckIDs(now - quickCheckLatestDays*budgetDaySeconds)
		if err != nil {
			return nil, err
		}
		if s.quick, err = model.ListFpQuickChecksBrief(ids); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// loadChannels reads the channels among ids: from the memory channel cache
// while it is on, else in one statement. A missing channel is left out;
// the readiness check reports it.
func (s *consoleSnapshot) loadChannels(ids []int) error {
	if len(ids) == 0 {
		return nil
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if common.MemoryCacheEnabled {
		for _, id := range ids {
			if channel, err := model.CacheGetChannel(id); err == nil {
				s.channels[id] = channel
			}
		}
		return nil
	}
	channels, err := model.GetChannelsByIds(ids)
	if err != nil {
		return err
	}
	for _, channel := range channels {
		s.channels[channel.Id] = channel
	}
	return nil
}

// baseline is the audit baseline of a baseline key and its data; nil when
// the key has none.
func (s *consoleSnapshot) baseline(key string) (*model.FpBaseline, BaselineData) {
	b := s.picked[key]
	if b == nil {
		return nil, BaselineData{}
	}
	return b, s.data[b.Id]
}

// compatible is auditCompatible on the snapshot's method versions.
func (s *consoleSnapshot) compatible(data BaselineData) error {
	return auditCompatibleWith(s.def, data, func() ([]model.FpMethodVersion, error) { return s.versions, nil })
}

// batchCandidates is auditBatchCandidates for KBF and FC on the snapshot.
func (s *consoleSnapshot) batchCandidates(key, layer string, data BaselineData) []model.FpProbeBatch {
	var ids []string
	switch layer {
	case LayerKBF:
		if data.KBF != nil {
			ids = data.KBF.BatchIDs
		}
	case LayerFC:
		if data.FC != nil {
			ids = data.FC.BatchIDs
		}
	}
	candidates := make([]model.FpProbeBatch, 0, len(ids))
	for _, id := range ids {
		b, ok := s.batches[id]
		if !ok || b.Status != model.FpBatchStatusActive || b.Layer != layer || b.ModelKey != key ||
			slices.ContainsFunc(candidates, func(c model.FpProbeBatch) bool { return c.BatchId == id }) {
			continue
		}
		candidates = append(candidates, b)
	}
	return candidates
}

// auditedModel is the AuditedModel of an enabled target (auditedModels'
// rules).
func (s *consoleSnapshot) auditedModel(target *model.FpAuditTarget) AuditedModel {
	m := AuditedModel{TargetID: target.Id, PublicName: target.PublicName, ModelKey: target.ModelKey,
		BaselineKey: target.BaselineKey(), AuditGroup: auditGroup(target)}
	baseline, data := s.baseline(m.BaselineKey)
	if baseline == nil {
		m.Skip = AuditGateNoBaseline
		return m
	}
	m.ReferenceID, m.SourceType, m.BaselineID = baseline.ReferenceId, baseline.SourceType, baseline.Id
	if s.defErr != nil || s.compatible(data) != nil {
		m.Skip = AuditGateMethodIncompatible
	}
	m.BaselineStale = baseline.Status == model.FpBaselineStatusStale || s.defErr == nil && !baselineFresh(baseline, s.now, s.def.Thresholds)
	if m.Skip == "" && nameInvalidForProtocol(target, data) {
		m.Skip = AuditGateNameInvalidForProtocol
	}
	if m.Skip == "" {
		for _, layer := range []string{LayerKBF, LayerFC} {
			if eligibleBatches(s.batchCandidates(m.BaselineKey, layer, data), s.def.Suite.Bank, nil, s.now) < auditBatchMinPerLayer {
				m.Skip = AuditGateBankLow
				break
			}
		}
	}
	if m.Skip == "" && s.accounts[m.AuditGroup] == nil {
		m.Skip = AuditGateAccountMissing
	}
	return m
}

// auditedModels are the AuditedModel of the enabled targets, in id order.
func (s *consoleSnapshot) auditedModels() []AuditedModel {
	models := make([]AuditedModel, 0, len(s.targets))
	for i := range s.targets {
		if s.targets[i].Enabled {
			models = append(models, s.auditedModel(&s.targets[i]))
		}
	}
	return models
}

// errNoAuditableBaseline is the readiness refusal of a target without an
// active or stale baseline (parameter "model", the baseline key).
var errNoAuditableBaseline = common.NewMessage("Model {{model}} has no baseline that can be audited")

// readiness is TargetReadiness on the snapshot.
func (s *consoleSnapshot) readiness(t *model.FpAuditTarget) error {
	baseline, data := s.baseline(t.BaselineKey())
	if baseline == nil {
		return common.NewMessage(errNoAuditableBaseline.Key, map[string]any{"model": t.BaselineKey()})
	}
	// The audits skip such a target (name_invalid_for_protocol); refuse it
	// while root can still choose another key or protocol.
	gemini := data.Protocol == ProtocolGemini || AuditProtocol(data, Protocol(t.AuditProtocol)) == ProtocolGemini
	if gemini && !GeminiModelNameValid(t.PublicName) {
		return common.NewMessage("Model name {{model}} cannot be audited on the Gemini protocol", map[string]any{"model": t.PublicName})
	}
	group := cmp.Or(t.AuditGroup, auditDefaultGroup)
	check := CurrentDeps().AuditGroupCheck
	if check == nil {
		return common.NewMessage("End-to-end audits are not configured")
	}
	tokenGroup := DefaultAuditTokenGroup()
	if account := s.accounts[group]; account != nil {
		tokenGroup = account.TokenGroup
	}
	if err := check(group, tokenGroup); err != nil {
		return err
	}
	ids := []int64{baseline.ReferenceId}
	for _, d := range data.Discriminators {
		ids = append(ids, d.ReferenceID)
	}
	for _, id := range ids {
		ref := s.refs[id]
		if ref == nil || ref.ChannelId <= 0 {
			continue
		}
		channel := s.channels[ref.ChannelId]
		if channel == nil {
			return gorm.ErrRecordNotFound
		}
		if groups := channel.GetGroups(); len(groups) != 1 || groups[0] != ReferenceGroup {
			return common.NewMessage("Reference channel {{id}} must belong only to group {{group}}", map[string]any{
				"id": ref.ChannelId, "group": ReferenceGroup,
			})
		}
	}
	return nil
}

// TargetReadiness refuses a target that audits could not serve safely
// (dr §18), with the rules checkFingerprintAuditTarget applies: its
// baseline key needs an active or stale baseline; a target audited on the
// Gemini path needs a public name the Gemini path can carry; its audit
// group must pass Deps.AuditGroupCheck (with the token group of the group's
// active audit account, or the default token group); and every
// channel-backed reference of the baseline, discriminators included, must
// sit only in the reference group. It reads one snapshot of the given
// targets; the bulk add and enable-ready read one snapshot for all their
// targets instead.
func TargetReadiness(targets []model.FpAuditTarget) ([]error, error) {
	s, err := loadConsoleSnapshot(model.DB, CurrentDeps().Now().Unix(), consoleSnapshotOptions{targets: targets})
	if err != nil {
		return nil, err
	}
	errs := make([]error, len(targets))
	for i := range targets {
		errs[i] = s.readiness(&targets[i])
	}
	return errs, nil
}

// ---------------------------------------------------------------------------
// Caches
// ---------------------------------------------------------------------------

// consoleCache is one cached console answer. It is also dropped when the
// settings (or the lab origin) differ from those it was built under, so a
// setting saved on this node shows at once.
type consoleCache[T any] struct {
	sync.Mutex
	at    int64
	ok    bool
	key   string
	value T
}

// consoleCacheKey identifies the settings a console answer depends on.
func consoleCacheKey() string {
	text, err := common.Marshal(operation_setting.GetFingerprintSetting())
	if err != nil {
		return ""
	}
	return string(text) + "\x00" + CurrentDeps().E2ELabOrigin
}

func (c *consoleCache[T]) get(now int64) (T, bool) {
	key := consoleCacheKey()
	c.Lock()
	defer c.Unlock()
	if c.ok && c.key == key && now >= c.at && now-c.at < consoleCacheTTL {
		return c.value, true
	}
	var zero T
	return zero, false
}

func (c *consoleCache[T]) put(now int64, value T) {
	key := consoleCacheKey()
	c.Lock()
	c.at, c.ok, c.key, c.value = now, true, key, value
	c.Unlock()
}

func (c *consoleCache[T]) drop() {
	c.Lock()
	c.ok = false
	c.Unlock()
}

var (
	overviewCache      consoleCache[AdminOverview]
	targetBudgetsCache consoleCache[[]TargetBudget]
	targetViewsCache   consoleCache[[]AuditTargetView]
)

// InvalidateConsoleCaches drops this node's console caches: the overview,
// the target budgets and views, the audited models, the site models and the
// latest quick checks. Every admin write of the fingerprint controllers
// calls it, and so do quick-check and registration completions on this
// node. Other nodes see a write once their few-second caches expire; the
// console sends ?fresh=1 for a short while after its own write.
func InvalidateConsoleCaches() {
	overviewCache.drop()
	targetBudgetsCache.drop()
	targetViewsCache.drop()
	resetAuditedModelsCache()
	siteModelsCache.Range(func(key, _ any) bool {
		siteModelsCache.Delete(key)
		return true
	})
	latestQuickChecksCache.drop()
	resetQuickTaskCache()
}

// ---------------------------------------------------------------------------
// Audit target views
// ---------------------------------------------------------------------------

// AuditTargetView is an audit target as the console lists it: the planner's
// view of a deep-on one (its baseline, whether that is stale, why audits
// skip it), whether a pending target is ready to enable and why not,
// whether its low bank only waits for log anchoring, whether its model key
// has a state in the transparency log (deleting or disabling it then
// appends a permanent annotation), its vendor, its quick checks, its public
// state exactly as users see it, and its deep status.
type AuditTargetView struct {
	model.FpAuditTarget
	BaselineId        int64            `json:"baseline_id"`
	BaselineStale     bool             `json:"baseline_stale"`
	Skip              string           `json:"skip"`
	Ready             bool             `json:"ready"`
	ReadyError        *common.Message  `json:"ready_error"`
	BankWaitingAnchor bool             `json:"bank_waiting_anchor"`
	LoggedState       bool             `json:"logged_state"`
	Vendor            string           `json:"vendor"`
	Quick             TargetQuickView  `json:"quick"`
	Public            TargetPublicView `json:"public"`
	DeepStatus        TargetDeepView   `json:"deep_status"`
}

// TargetQuickView is a target's quick checks on the site path: its newest
// reading (succeeded), a newer attempt that ended otherwise (a budget
// refusal, a failure), its next scheduled check, whether one runs, and what
// its name lets a quick check do.
type TargetQuickView struct {
	Reading   *QuickCheckBrief `json:"reading"`
	Attempt   *QuickCheckBrief `json:"attempt"`
	NextAt    int64            `json:"next_at"`
	Running   bool             `json:"running"`
	Supported bool             `json:"supported"`
	Alias     bool             `json:"alias"`
}

// TargetPublicView is a target's item on the user page (all empty when it
// is not listed).
type TargetPublicView struct {
	Listed         bool   `json:"listed"`
	Paused         bool   `json:"paused"`
	State          string `json:"state"`
	Reason         string `json:"reason"`
	Basis          string `json:"basis"`
	LastCheckedDay string `json:"last_checked_day"`
	EventDay       string `json:"event_day"`
	ClearPasses    int    `json:"clear_passes"`
}

// TargetDeepView is a target's e2e status (empty when it has none).
type TargetDeepView struct {
	State     string `json:"state"`
	Reason    string `json:"reason"`
	LastRunAt int64  `json:"last_run_at"`
	Runs7d    int    `json:"runs_7d"`
	Pass7d    int    `json:"pass_7d"`
}

// AuditTargetViews lists every audit target with its view at now (cached
// 10 seconds unless fresh).
func AuditTargetViews(now int64, fresh bool) ([]AuditTargetView, error) {
	if !fresh {
		if views, ok := targetViewsCache.get(now); ok {
			return slices.Clone(views), nil
		}
	}
	s, err := loadConsoleSnapshot(model.DB, now, consoleSnapshotOptions{statuses: true, quick: true, committed: true})
	if err != nil {
		return nil, err
	}
	logged := map[string]bool{}
	deep := map[string]*model.FpModelStatus{}
	for i, st := range s.statuses {
		if st.StateLogIndex >= 0 {
			logged[st.ModelKey] = true
		}
		if st.Path == model.FpPathE2E {
			deep[st.ModelKey] = &s.statuses[i]
		}
	}
	// The newest finished site-path check of each target (any status), and
	// the newest succeeded one: one GROUP BY and one read.
	latestSite := map[int64]model.FpQuickCheck{}
	for _, q := range s.quick {
		if q.Path == model.FpQuickCheckPathSite && q.Id > latestSite[q.TargetId].Id {
			latestSite[q.TargetId] = q
		}
	}
	readingIDs, err := model.ListLatestFpQuickReadingIDs(now - quickCheckLatestDays*budgetDaySeconds)
	if err != nil {
		return nil, err
	}
	readings, err := model.ListFpQuickChecksBrief(readingIDs)
	if err != nil {
		return nil, err
	}
	latestReading := make(map[int64]model.FpQuickCheck, len(readings))
	for _, q := range readings {
		latestReading[q.TargetId] = q
	}
	active, err := model.ListActiveFpQuickChecks()
	if err != nil {
		return nil, err
	}
	nextAt, running := map[int64]int64{}, map[int64]bool{}
	for _, q := range active {
		if q.Path != model.FpQuickCheckPathSite {
			continue
		}
		switch q.Status {
		case model.FpQuickCheckStatusRunning:
			running[q.TargetId] = true
		case model.FpQuickCheckStatusPending:
			if at, ok := nextAt[q.TargetId]; !ok || q.ScheduledAt < at {
				nextAt[q.TargetId] = q.ScheduledAt
			}
		}
	}
	list, err := PublicModelSummaries(now)
	if err != nil {
		return nil, err
	}
	public := make(map[int64]*PublicModelSummary, len(list.Items))
	for i := range list.Items {
		public[list.Items[i].TargetId] = &list.Items[i]
	}
	views := make([]AuditTargetView, len(s.targets))
	for i := range s.targets {
		t := &s.targets[i]
		view := AuditTargetView{FpAuditTarget: *t, LoggedState: logged[t.ModelKey]}
		nameReal, _ := RealModelOf(t.PublicName, nil)
		claim := quickcheck.NewClaim(nameReal)
		view.Vendor = publicVendorOf(claim)
		view.Quick = TargetQuickView{NextAt: nextAt[t.Id], Running: running[t.Id], Supported: claim.Supported(), Alias: quickNameKindOf(nameReal) == quickNameAlias}
		if q, ok := latestReading[t.Id]; ok {
			brief := quickCheckBrief(&q)
			view.Quick.Reading = &brief
		}
		if q, ok := latestSite[t.Id]; ok && (view.Quick.Reading == nil || q.Id > view.Quick.Reading.Id) {
			brief := quickCheckBrief(&q)
			view.Quick.Attempt = &brief
		}
		if item := public[t.Id]; item != nil {
			view.Public = TargetPublicView{Listed: true, Paused: item.Paused, State: item.State, Reason: item.Reason, Basis: item.Basis,
				LastCheckedDay: item.LastCheckedDay, EventDay: item.EventDay, ClearPasses: item.ClearPasses}
		}
		if st := deep[t.ModelKey]; st != nil {
			view.DeepStatus = TargetDeepView{State: st.State, Reason: st.Reason, LastRunAt: st.LastRunAt, Runs7d: st.Runs7d, Pass7d: st.Pass7d}
		}
		if t.Enabled {
			m := s.auditedModel(t)
			view.BaselineId, view.BaselineStale, view.Skip = m.BaselineID, m.BaselineStale, m.Skip
			view.BankWaitingAnchor = m.Skip == AuditGateBankLow && s.committed[m.BaselineID]
		}
		if t.PendingEnable && !t.Enabled {
			err := s.readiness(t)
			view.Ready = err == nil
			view.ReadyError = consoleMessage(err)
		}
		views[i] = view
	}
	targetViewsCache.put(now, views)
	return slices.Clone(views), nil
}

// consoleMessage is err as a console message: a *common.Message as it is,
// any other error as the fixed internal-error key (its text is logged, not
// shown). nil for nil.
func consoleMessage(err error) *common.Message {
	if err == nil {
		return nil
	}
	var message *common.Message
	if errors.As(err, &message) {
		return message
	}
	common.SysError(common.LogText("fingerprint console: %v", err))
	return common.NewMessage("Internal Server Error!")
}

// ---------------------------------------------------------------------------
// Target budgets on the snapshot
// ---------------------------------------------------------------------------

// baselineTokensBatch fills the BaselineTokens cache for the baselines that
// are not cached, in one GROUP BY over their registration runs.
func baselineTokensBatch(baselines []*model.FpBaseline) (map[int64]BaselineTokenProfile, error) {
	now := CurrentDeps().Now()
	profiles := make(map[int64]BaselineTokenProfile, len(baselines))
	runOf := map[int64][]int64{}
	var runIDs []int64
	for _, b := range baselines {
		if cached, ok := baselineTokensCache.Load(b.Id); ok {
			entry := cached.(baselineTokensEntry)
			if now.Sub(entry.at) < baselineTokensTTL && !now.Before(entry.at) {
				profiles[b.Id] = entry.profile
				continue
			}
		}
		if b.RegistrationRunId <= 0 {
			profiles[b.Id] = BaselineTokenProfile{}
			baselineTokensCache.Store(b.Id, baselineTokensEntry{profile: profiles[b.Id], at: now})
			continue
		}
		runOf[b.RegistrationRunId] = append(runOf[b.RegistrationRunId], b.Id)
		runIDs = append(runIDs, b.RegistrationRunId)
	}
	if len(runIDs) == 0 {
		return profiles, nil
	}
	slices.Sort(runIDs)
	sums, err := model.SumFpProbeResultTokensByRuns(slices.Compact(runIDs))
	if err != nil {
		return nil, err
	}
	byRun := map[int64][]model.FpProbeTokenSum{}
	for _, sum := range sums {
		byRun[sum.RunId] = append(byRun[sum.RunId], sum)
	}
	for run, ids := range runOf {
		profile := baselineTokenMeansFromSums(byRun[run])
		for _, id := range ids {
			profiles[id] = profile
			baselineTokensCache.Store(id, baselineTokensEntry{profile: profile, at: now})
		}
	}
	return profiles, nil
}

// baselineTokenMeansFromSums is baselineTokenMeans over per layer and
// source sums of the rows instead of the rows.
func baselineTokenMeansFromSums(sums []model.FpProbeTokenSum) BaselineTokenProfile {
	type mean struct{ in, out, nIn, nOut float64 }
	means := map[string]*mean{}
	own := []string{sourceTarget, sourceSelf, sourceFresh, sourceFCDerivation, sourceFCReference, sourceFCHoldout}
	for _, sum := range sums {
		if !slices.Contains(own, sum.Source) || strings.HasPrefix(sum.Source, sourceSubstitute) {
			continue
		}
		m := means[sum.Layer]
		if m == nil {
			m = &mean{}
			means[sum.Layer] = m
		}
		m.in += float64(sum.InSum)
		m.nIn += float64(sum.InN)
		m.out += float64(sum.OutSum)
		m.nOut += float64(sum.OutN)
	}
	get := func(layer string) (float64, float64) {
		m := means[layer]
		if m == nil {
			return 0, 0
		}
		var in, out float64
		if m.nIn > 0 {
			in = m.in / m.nIn
		}
		if m.nOut > 0 {
			out = m.out / m.nOut
		}
		return in, out
	}
	var p BaselineTokenProfile
	p.L1In, p.L1Out = get(LayerL1)
	p.KBFIn, p.KBFOut = get(LayerKBF)
	p.FCIn, p.FCOut = get(LayerFC)
	p.L0In, p.L0Out = get(LayerL0)
	return p
}

// targetBudgets is TargetBudgets on the snapshot.
func (s *consoleSnapshot) targetBudgets(settings *operation_setting.FingerprintSetting) ([]TargetBudget, error) {
	budgets := []TargetBudget{}
	if s.defErr != nil {
		return budgets, nil
	}
	var baselines []*model.FpBaseline
	for _, t := range s.targets {
		if b := s.picked[t.BaselineKey()]; t.Enabled && b != nil && !slices.Contains(baselines, b) {
			baselines = append(baselines, b)
		}
	}
	profiles, err := baselineTokensBatch(baselines)
	if err != nil {
		return nil, err
	}
	usable, _, err := fillersUsable(s.def, settings)
	if err != nil {
		return nil, err
	}
	for i := range s.targets {
		target := &s.targets[i]
		if !target.Enabled {
			continue
		}
		b := TargetBudget{TargetID: target.Id, Model: target.ModelKey, AuditsPerDay: auditRate(s.def, settings, target)}
		if baseline, data := s.baseline(target.BaselineKey()); baseline != nil {
			price := Price{Basis: PriceBasisReferenceList}
			if ref := s.refs[baseline.ReferenceId]; ref != nil {
				price.InPerM, price.OutPerM = ref.PriceInputPerM, ref.PriceOutputPerM
			}
			b.PerAudit, _, b.RefPerAudit, _ = EstimateRun(nominalAuditSlotsWith(s.def, data, settings, usable), profiles[baseline.Id],
				data.Profile.Limits, s.def.Suite.Lineup.References, price)
		}
		b.PerDay, b.RefPerDay = scaleAmount(b.PerAudit, b.AuditsPerDay), scaleAmount(b.RefPerAudit, b.AuditsPerDay)
		budgets = append(budgets, b)
	}
	return budgets, nil
}

// ---------------------------------------------------------------------------
// Bulk add and enable-ready (C, G)
// ---------------------------------------------------------------------------

const (
	bulkMaxNames  = 500
	bulkChunkSize = 100
)

// RelayAuditsPerDay is the audit frequency a relay name starts deep
// comparison with (spec 9.1 item 1), whenever deep comparison is turned on
// while its frequency follows the setting: its REJECTs queue confirm
// audits, which are always admitted.
const RelayAuditsPerDay = 1

// Skip reasons of a bulk add.
const (
	BulkSkipExists      = "exists"
	BulkSkipNameInvalid = "name_invalid"
)

// BulkAddRequest is the body of POST /audit-targets/bulk. QuickCheck puts
// the names in the regular quick checks (the handler reads an absent member
// as true); Deep turns deep comparison on for them (enabled when the audit
// checks pass, else waiting for the baseline), and only then does Relay
// change the audit frequency.
type BulkAddRequest struct {
	Names      []string `json:"names"`
	AuditGroup string   `json:"audit_group"`
	Relay      bool     `json:"relay"`
	QuickCheck bool     `json:"quick_check"`
	Deep       bool     `json:"deep"`
	// BaselineModelKey, when set (one-click setup, which also sets Deep), is
	// the baseline key of every name, and an existing disabled target of a
	// name is pointed at it and marked pending instead of being skipped.
	BaselineModelKey string `json:"-"`
}

// BulkCreated is one target a bulk add created (or, for one-click setup,
// re-pointed: Created false).
type BulkCreated struct {
	Id               int64           `json:"id"`
	PublicName       string          `json:"public_name"`
	Enabled          bool            `json:"enabled"`
	PendingEnable    bool            `json:"pending_enable"`
	BaselineModelKey string          `json:"baseline_model_key"`
	NotReady         *common.Message `json:"not_ready"`
	Created          bool            `json:"created"`
}

// BulkSkipped is a name a bulk add left out.
type BulkSkipped struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// BulkAddResult is the answer of a bulk add; QuickCount is how many names
// it put in the regular quick checks.
type BulkAddResult struct {
	Created      []BulkCreated `json:"created"`
	Skipped      []BulkSkipped `json:"skipped"`
	EnabledCount int           `json:"enabled_count"`
	PendingCount int           `json:"pending_count"`
	AuditsStart  int           `json:"audits_start"`
	QuickCount   int           `json:"quick_count"`
}

// errBulkSize refuses an empty or oversized bulk list.
var errBulkSize = common.NewMessage("Field {{field}} must be between {{min}} and {{max}}",
	map[string]any{"field": "names", "min": 1, "max": bulkMaxNames})

// BulkAddTargets adds the site names as audit targets: each gets the
// detected real model as its baseline key (the model key of an existing
// reference of it, else the real model when its vendor is known) and the
// quick-check flag. With Deep, a name is enabled when the audit checks pass,
// else saved disabled and pending with the failure; without it deep
// comparison stays off (no readiness check, the relay flag stored as sent
// with the global frequency). A remote database pays a fixed number of
// statements plus one insert per 100 names: one snapshot for every check,
// one read of the existing targets by name, one of the recorded keys,
// chunked inserts (a chunk that hits a concurrent duplicate is retried row
// by row).
func BulkAddTargets(req BulkAddRequest, now int64) (BulkAddResult, error) {
	result := BulkAddResult{Created: []BulkCreated{}, Skipped: []BulkSkipped{}}
	names := model.TrimFpNames(req.Names)
	if len(names) == 0 || len(names) > bulkMaxNames || len(req.AuditGroup) > 64 {
		return result, errBulkSize
	}
	group := strings.TrimSpace(req.AuditGroup)
	existing, err := model.ListFpAuditTargetsByPublicNames(names)
	if err != nil {
		return result, err
	}
	refs, err := model.ListFpReferences()
	if err != nil {
		return result, err
	}
	recorded, err := listRecordedKeys(refs)
	if err != nil {
		return result, err
	}
	folds := map[string]bool{}
	for _, key := range recorded {
		folds[model.FpFoldedKeyHash(key)] = true
	}
	usedFolds := map[string]*model.FpAuditTarget{}
	for i := range existing {
		usedFolds[model.FpFoldedKeyHash(existing[i].PublicName)] = &existing[i]
		usedFolds[model.FpFoldedKeyHash(existing[i].ModelKey)] = &existing[i]
	}

	// The channels behind the names, for their real model.
	var channels map[string][]*model.Channel
	if req.BaselineModelKey == "" {
		groups := CurrentDeps().usableGroups(cmp.Or(group, auditDefaultGroup))
		if channels, err = siteNameChannels(groups, names); err != nil {
			return result, err
		}
	}
	var fresh []model.FpAuditTarget
	var repoint []*model.FpAuditTarget
	for _, name := range names {
		if !TargetNameValid(name) {
			result.Skipped = append(result.Skipped, BulkSkipped{name, BulkSkipNameInvalid})
			continue
		}
		fold := model.FpFoldedKeyHash(name)
		if other := usedFolds[fold]; other != nil {
			if req.BaselineModelKey != "" && other.PublicName == name && !other.Enabled {
				repoint = append(repoint, other)
				continue
			}
			result.Skipped = append(result.Skipped, BulkSkipped{name, BulkSkipExists})
			continue
		}
		if folds[fold] && !slices.Contains(recorded, name) {
			// Another recorded key folds to this one: MySQL would join them.
			result.Skipped = append(result.Skipped, BulkSkipped{name, BulkSkipExists})
			continue
		}
		key := req.BaselineModelKey
		if key == "" {
			var upstreams []string
			for _, ch := range channels[name] {
				upstream, _ := mappedUpstreamModel(ch.GetModelMapping(), name)
				upstreams = append(upstreams, upstream)
			}
			real, _ := RealModelOf(name, upstreams)
			if ref := matchingReference(refs, real, model.FpReferenceRoleReference); ref != nil {
				key = ref.ModelKey
			} else if VendorOf(real) != "" {
				key = real
			}
		}
		if key == name {
			key = ""
		}
		usedFolds[fold] = &model.FpAuditTarget{PublicName: name}
		target := model.FpAuditTarget{ModelKey: name, PublicName: name, BaselineModelKey: key, Relay: req.Relay,
			QuickCheck: req.QuickCheck, AuditGroup: group}
		if req.Relay && req.Deep {
			target.AuditsPerDay = RelayAuditsPerDay
		}
		fresh = append(fresh, target)
	}

	// One snapshot answers every readiness check.
	checks := slices.Clone(fresh)
	for _, t := range repoint {
		copied := *t
		copied.BaselineModelKey = req.BaselineModelKey
		if copied.BaselineModelKey == copied.ModelKey {
			copied.BaselineModelKey = ""
		}
		checks = append(checks, copied)
	}
	errs := make([]error, len(checks))
	if len(checks) > 0 && (req.Deep || len(repoint) > 0) {
		snapshot, err := loadConsoleSnapshot(model.DB, now, consoleSnapshotOptions{targets: checks})
		if err != nil {
			return result, err
		}
		for i := range checks {
			errs[i] = snapshot.readiness(&checks[i])
		}
	}
	for i := range fresh {
		fresh[i].Enabled = req.Deep && errs[i] == nil
		fresh[i].PendingEnable = req.Deep && errs[i] != nil
	}
	enabled := operation_setting.GetFingerprintSetting().Enabled
	report := func(t *model.FpAuditTarget, readyErr error, created bool) {
		item := BulkCreated{Id: t.Id, PublicName: t.PublicName, Enabled: t.Enabled, PendingEnable: t.PendingEnable,
			BaselineModelKey: t.BaselineKey(), NotReady: consoleMessage(readyErr), Created: created}
		result.Created = append(result.Created, item)
		switch {
		case t.Enabled:
			result.EnabledCount++
			if enabled {
				result.AuditsStart++
			}
		case t.PendingEnable:
			result.PendingCount++
		}
		if t.QuickCheck {
			result.QuickCount++
		}
	}

	// Also when the database fails in the middle: what came before is stored.
	defer InvalidatePublicModelSummaries()
	defer InvalidateConsoleCaches()
	// Insert in chunks of 100; a failed chunk is retried row by row.
	for start := 0; start < len(fresh); start += bulkChunkSize {
		chunk := fresh[start:min(start+bulkChunkSize, len(fresh))]
		if err := model.DB.Transaction(func(tx *gorm.DB) error { return model.InsertFpAuditTargetsTx(tx, chunk) }); err == nil {
			for i := range chunk {
				report(&chunk[i], errs[start+i], true)
			}
			continue
		}
		for i := range chunk {
			row := []model.FpAuditTarget{chunk[i]}
			err := model.DB.Transaction(func(tx *gorm.DB) error { return model.InsertFpAuditTargetsTx(tx, row) })
			if err != nil && !model.IsUniqueConflict(err) {
				return result, err
			}
			if err != nil {
				result.Skipped = append(result.Skipped, BulkSkipped{chunk[i].PublicName, BulkSkipExists})
				continue
			}
			report(&row[0], errs[start+i], true)
		}
	}
	for i, t := range repoint {
		readyErr := errs[len(fresh)+i]
		// A disabled target root already had is pointed at the key and
		// left for "enable when ready", never enabled here.
		fields := map[string]any{"baseline_model_key": checks[len(fresh)+i].BaselineModelKey, "pending_enable": true,
			"quick_check": t.QuickCheck || req.QuickCheck}
		if err := model.UpdateFpAuditTarget(t.Id, fields); err != nil {
			return result, err
		}
		updated := checks[len(fresh)+i]
		updated.Enabled, updated.PendingEnable, updated.QuickCheck = false, true, t.QuickCheck || req.QuickCheck
		report(&updated, readyErr, false)
	}
	return result, nil
}

// listRecordedKeys are the model keys of the status rows, the references
// (given) and the baselines: two statements.
func listRecordedKeys(refs []model.FpReference) ([]string, error) {
	var keys []string
	for _, table := range []any{&model.FpModelStatus{}, &model.FpBaseline{}} {
		var list []string
		if err := model.DB.Model(table).Pluck("model_key", &list).Error; err != nil {
			return nil, err
		}
		keys = append(keys, list...)
	}
	for _, r := range refs {
		keys = append(keys, r.ModelKey)
	}
	slices.Sort(keys)
	return slices.Compact(keys), nil
}

// Limits of a bulk update: ids per request, and per request that changes
// deep comparison (each readiness check, each annotation of a logged state).
const (
	bulkUpdateMaxIDs     = 1000
	bulkUpdateMaxDeepIDs = 200
)

// AuditStopNote is the annotation logged on a model's latest state when its
// deep comparison is stopped.
const AuditStopNote = "Audits of this model were stopped by the operator"

// BulkUpdateRequest is the body of POST /audit-targets/bulk-update: the
// targets ids and what to set on all of them.
type BulkUpdateRequest struct {
	IDs        []int64 `json:"ids"`
	QuickCheck *bool   `json:"quick_check"`
	Deep       *bool   `json:"deep"`
	Relay      *bool   `json:"relay"`
}

// BulkUpdateFailure is a target a bulk update could not switch deep
// comparison on for.
type BulkUpdateFailure struct {
	Id         int64           `json:"id"`
	PublicName string          `json:"public_name"`
	Error      *common.Message `json:"error"`
}

// BulkUpdateResult is the answer of a bulk update. Updated counts the
// targets whose row changed; AnnotationFailed lists model keys (root-only
// console data).
type BulkUpdateResult struct {
	Updated          int                 `json:"updated"`
	DeepEnabled      []int64             `json:"deep_enabled"`
	DeepWaiting      []int64             `json:"deep_waiting"`
	DeepStopped      []int64             `json:"deep_stopped"`
	Annotated        int                 `json:"annotated"`
	AnnotationFailed []string            `json:"annotation_failed"`
	Failed           []BulkUpdateFailure `json:"failed"`
}

var (
	errBulkUpdateNothing = common.NewMessage("Nothing to update: send quick_check or deep")
	errBulkUpdateRelay   = common.NewMessage("relay can only be sent together with deep set to true")
)

// BulkUpdateTargets sets the regular quick checks and deep comparison of
// many targets at once. quick_check is written to every target (one
// statement per 500 ids). deep true leaves the deep-on targets alone and
// checks the others on one snapshot: a ready target is switched on, one
// without an auditable baseline waits for it, any other failure is listed;
// relay is written for the switched-on targets, and a relay target (sent or
// stored) starts at RelayAuditsPerDay when its frequency follows the
// setting. deep false switches deep comparison off
// and appends one permanent "audits stopped" annotation per formerly
// deep-on target whose model has a logged state. Switching checks off never
// hides a live accusation (the user page's listing rule).
func BulkUpdateTargets(ctx context.Context, req BulkUpdateRequest, now int64) (BulkUpdateResult, error) {
	result := BulkUpdateResult{DeepEnabled: []int64{}, DeepWaiting: []int64{}, DeepStopped: []int64{}, AnnotationFailed: []string{},
		Failed: []BulkUpdateFailure{}}
	limit := bulkUpdateMaxIDs
	if req.Deep != nil {
		limit = bulkUpdateMaxDeepIDs
	}
	if len(req.IDs) == 0 || len(req.IDs) > limit {
		return result, common.NewMessage("Field {{field}} must be between {{min}} and {{max}}", map[string]any{"field": "ids", "min": 1, "max": limit})
	}
	if req.QuickCheck == nil && req.Deep == nil {
		return result, errBulkUpdateNothing
	}
	if req.Relay != nil && (req.Deep == nil || !*req.Deep) {
		return result, errBulkUpdateRelay
	}
	seen := make(map[int64]bool, len(req.IDs))
	for _, id := range req.IDs {
		if seen[id] {
			return result, common.NewMessage("Duplicate audit target {{id}}", map[string]any{"id": id})
		}
		seen[id] = true
	}
	all, err := model.ListFpAuditTargets(false)
	if err != nil {
		return result, err
	}
	byID := make(map[int64]*model.FpAuditTarget, len(all))
	for i := range all {
		byID[all[i].Id] = &all[i]
	}
	targets := make([]*model.FpAuditTarget, 0, len(req.IDs))
	for _, id := range req.IDs {
		t := byID[id]
		if t == nil {
			return result, common.NewMessage("Audit target {{id}} was not found", map[string]any{"id": id})
		}
		targets = append(targets, t)
	}
	changed := map[int64]bool{}

	if req.QuickCheck != nil {
		var ids []int64
		for _, t := range targets {
			ids = append(ids, t.Id)
			if t.QuickCheck != *req.QuickCheck {
				changed[t.Id] = true
			}
		}
		if err := model.SetFpAuditTargetsQuickCheck(ids, *req.QuickCheck); err != nil {
			return result, err
		}
	}

	var stopped []*model.FpAuditTarget
	switch {
	case req.Deep != nil && *req.Deep:
		var candidates []model.FpAuditTarget
		for _, t := range targets {
			if !t.Enabled {
				candidates = append(candidates, *t)
			}
		}
		if len(candidates) > 0 {
			snapshot, err := loadConsoleSnapshot(model.DB, now, consoleSnapshotOptions{targets: candidates})
			if err != nil {
				return result, err
			}
			for i := range candidates {
				t := &candidates[i]
				err := snapshot.readiness(t)
				var message *common.Message
				waiting := errors.As(err, &message) && message.Key == errNoAuditableBaseline.Key
				switch {
				case err == nil:
					result.DeepEnabled = append(result.DeepEnabled, t.Id)
				case waiting:
					result.DeepWaiting = append(result.DeepWaiting, t.Id)
				default:
					result.Failed = append(result.Failed, BulkUpdateFailure{Id: t.Id, PublicName: t.PublicName, Error: consoleMessage(err)})
					continue
				}
				fields := map[string]any{"enabled": !waiting, "pending_enable": waiting}
				relay := t.Relay
				if req.Relay != nil {
					relay = *req.Relay
					fields["relay"] = relay
				}
				if relay && t.AuditsPerDay == 0 {
					fields["audits_per_day"] = RelayAuditsPerDay
				}
				if err := model.UpdateFpAuditTarget(t.Id, fields); err != nil {
					return result, err
				}
				changed[t.Id] = true
			}
		}
	case req.Deep != nil:
		var ids []int64
		for _, t := range targets {
			if t.Enabled || t.PendingEnable {
				ids = append(ids, t.Id)
				changed[t.Id] = true
			}
			if t.Enabled {
				stopped = append(stopped, t)
				result.DeepStopped = append(result.DeepStopped, t.Id)
			}
		}
		if err := model.DisableFpAuditTargets(ids); err != nil {
			return result, err
		}
	}
	result.Updated = len(changed)
	InvalidateConsoleCaches()
	InvalidatePublicModelSummaries()

	if len(stopped) > 0 {
		statuses, err := model.ListFpModelStatuses()
		if err != nil {
			return result, err
		}
		latest := map[string]int64{}
		for _, st := range statuses {
			if st.StateLogIndex >= 0 {
				latest[st.ModelKey] = max(latest[st.ModelKey], st.StateLogIndex)
			}
		}
		for _, t := range stopped {
			index, ok := latest[t.ModelKey]
			if !ok {
				continue
			}
			if _, err := AppendAnnotation(ctx, index, AuditStopNote); err != nil {
				common.SysError(common.LogText("fingerprint: the stop annotation of model %s on log entry %d failed: %v", t.ModelKey, index, err))
				result.AnnotationFailed = append(result.AnnotationFailed, t.ModelKey)
				continue
			}
			result.Annotated++
		}
	}
	return result, nil
}

// EnableReadyFailure is a pending target whose checks still fail.
type EnableReadyFailure struct {
	Id         int64           `json:"id"`
	PublicName string          `json:"public_name"`
	Error      *common.Message `json:"error"`
}

// EnableReadyResult is the answer of POST /audit-targets/enable-ready.
type EnableReadyResult struct {
	Enabled []int64              `json:"enabled"`
	Failed  []EnableReadyFailure `json:"failed"`
}

// EnableReadyTargets enables the pending targets among ids (every pending
// target when ids is empty) whose checks pass now, in one statement, and
// lists the others with their failure.
func EnableReadyTargets(ids []int64, now int64) (EnableReadyResult, error) {
	result := EnableReadyResult{Enabled: []int64{}, Failed: []EnableReadyFailure{}}
	all, err := model.ListFpAuditTargets(false)
	if err != nil {
		return result, err
	}
	pending := slices.DeleteFunc(all, func(t model.FpAuditTarget) bool {
		return t.Enabled || !t.PendingEnable || len(ids) > 0 && !slices.Contains(ids, t.Id)
	})
	if len(pending) == 0 {
		return result, nil
	}
	snapshot, err := loadConsoleSnapshot(model.DB, now, consoleSnapshotOptions{targets: pending})
	if err != nil {
		return result, err
	}
	var ready []int64
	for i := range pending {
		if err := snapshot.readiness(&pending[i]); err != nil {
			result.Failed = append(result.Failed, EnableReadyFailure{Id: pending[i].Id, PublicName: pending[i].PublicName, Error: consoleMessage(err)})
			continue
		}
		ready = append(ready, pending[i].Id)
	}
	if len(ready) > 0 {
		if err := model.DB.Transaction(func(tx *gorm.DB) error {
			_, err := model.EnableFpAuditTargetsTx(tx, ready)
			return err
		}); err != nil {
			return result, err
		}
		result.Enabled = ready
		InvalidateConsoleCaches()
		InvalidatePublicModelSummaries()
	}
	return result, nil
}
