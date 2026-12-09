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
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"math"
	mrand "math/rand/v2"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/probe"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"gorm.io/gorm"
)

// The filler corpus generation: a run of kind filler_pool asks a reference,
// under a plan root confirmed, first for a sealed list of everyday topics
// per language (the corpus's own recipe), then for messages that follow
// specs drawn with crypto/rand from those topics and the code lists of
// probe/filler.go. Each valid, unique message is sealed into its own
// fp_filler_items row of a draft corpus, which root spot-checks before it
// is used. The run uses the registration machinery (the confirmed plan
// hash, the budget guard, the retries and the sealed working state) through
// the fingerprint_register task: RunRegistration routes it here. It never
// reads relay, log or passive data, and no filler text reaches a probe
// result, the run's public progress, its error or the server log.

// Bounds and defaults of a filler corpus plan.
const (
	minFillerItems         = 500
	maxFillerItems         = 50000
	defaultFillerItems     = 10000
	fillerLanguageMinShare = 0.05
	fillerShareTolerance   = 1e-9
)

// Sizes of the generation: about items/40 topics per language (at most
// fillerMaxTopics, so the sealed state stays small), fillerTopicTokens
// output tokens per topic line, request chunks filling at most
// fillerChunkShare of the generation output limit with at most
// fillerMaxChunk items, and fillerChunksPerStep requests per committed
// step.
const (
	fillerItemsPerTopic   = 40
	fillerMaxTopics       = 300
	fillerTopicTokens     = 60
	fillerMinTopicsPerReq = 10
	fillerTopicAttempts   = 3
	fillerChunkShare      = 0.7
	fillerMaxChunk        = 25
	fillerChunksPerStep   = 16
	fillerSpecTokens      = 60
	fillerReviewSample    = 30
	fillerRenumberBatch   = 500
	fillerCorpusIDBytes   = 6
)

// Steps and probe-result sources of a filler pool run.
const (
	stepFillerTopics  = "filler_topics"
	stepFillerShuffle = "filler_shuffle"
	stepFillerSeal    = "filler_seal"

	sourceFillerTopics = "filler_topics"
	sourceFillerItems  = "filler_items"
)

// fillerDigestLabel derives the data-key subkey of the item digests.
const fillerDigestLabel = "fp-filler-digest-v1"

// Console messages of the filler corpora.
const (
	errFillerLanguages     = "Filler languages must be shares of {{languages}} that add up to 1"
	errFillerNotFound      = "Filler corpus {{id}} was not found"
	errFillerNotReviewable = "Filler corpus {{id}} is not a draft awaiting review"
	errFillerNotActive     = "Filler corpus {{id}} is not active"
	errFillerNoTopics      = "Only {{count}} usable filler topics were produced for language {{language}}"
	errFillerNoItems       = "Only {{count}} usable filler items were produced; at least {{min}} are needed"
)

// newFillerShuffleKey draws the key of a corpus's item order. Tests may
// replace it.
var newFillerShuffleKey = func() [32]byte {
	var key [32]byte
	_, _ = rand.Read(key[:]) // crypto/rand.Read never returns an error (it crashes instead).
	return key
}

// FillerPoolOptions choose a filler corpus generation. Zero values take the
// defaults: 10000 items and the registration_max_usd setting. Languages are
// the shares of the site's traffic per language of probe.FillerLanguages,
// each 0 or at least 0.05, adding up to 1; the admin states them, and no
// user content is read.
type FillerPoolOptions struct {
	Items     int                `json:"items"`
	Languages map[string]float64 `json:"languages"`
	MaxUSD    float64            `json:"max_usd"`
}

// FillerPoolPlan is the estimate of a filler corpus generation an
// administrator confirms. Hash covers the reference row, the resolved
// options and the settings.
type FillerPoolPlan struct {
	ReferenceID  int64                `json:"reference_id"`
	ModelKey     string               `json:"model_key"`
	Options      FillerPoolOptions    `json:"options"`
	Settings     RegistrationSettings `json:"settings"`
	Steps        []PlanStep           `json:"steps"`
	Requests     int                  `json:"requests"`
	InputTokens  int64                `json:"input_tokens"`
	OutputTokens int64                `json:"output_tokens"`
	CostUSD      float64              `json:"cost_usd"`
	MaxUSD       float64              `json:"max_usd"`
	Hash         string               `json:"hash"`
}

// FillerPoolResult is what a finished generation reports in its public
// progress: the corpus, its items per language and the dropped candidates
// per reason (counts only).
type FillerPoolResult struct {
	CorpusID      string         `json:"corpus_id"`
	Items         int            `json:"items"`
	ByLanguage    map[string]int `json:"by_language"`
	Dropped       map[string]int `json:"dropped"`
	BudgetStopped bool           `json:"budget_stopped"`
}

// fillerPoolState is the sealed working state of a filler pool run: the
// corpus id, the topic list per language, the items stored so far (their
// provisional idx is -(k+1) for the k-th), their counts, and the key of the
// final item order.
type fillerPoolState struct {
	CorpusID      string                         `json:"corpus_id"`
	Topics        map[string][]probe.FillerTopic `json:"topics"`
	Stored        int                            `json:"stored"`
	ByLanguage    map[string]int                 `json:"by_language"`
	Dropped       map[string]int                 `json:"dropped"`
	BudgetStopped bool                           `json:"budget_stopped,omitempty"`
	ShuffleKey    string                         `json:"shuffle_key,omitempty"`
}

// fillerChunk is one generation request of a plan: its length bucket and
// item count.
type fillerChunk struct {
	length probe.FillerLength
	items  int
}

// fillerChunkSize is the item count of one request of length bucket l for
// a generation output limit of generation tokens.
func fillerChunkSize(generation int, l probe.FillerLength) int {
	return min(max(int(math.Floor(fillerChunkShare*float64(generation)/float64(l.MaxTokens))), 1), fillerMaxChunk)
}

// fillerChunks are the generation requests of a corpus of items items: the
// items of each length bucket (by its share, the rest to the first) in
// chunks of fillerChunkSize.
func fillerChunks(items, generation int) []fillerChunk {
	counts := make([]int, len(probe.FillerLengths))
	assigned := 0
	for i, l := range probe.FillerLengths {
		counts[i] = int(math.Floor(float64(items) * l.Share))
		assigned += counts[i]
	}
	counts[0] += items - assigned
	var chunks []fillerChunk
	for i, l := range probe.FillerLengths {
		size := fillerChunkSize(generation, l)
		for left := counts[i]; left > 0; left -= size {
			chunks = append(chunks, fillerChunk{length: l, items: min(size, left)})
		}
	}
	return chunks
}

// fillerTopicCount is the number of topics a language of a corpus of items
// items gets.
func fillerTopicCount(items int) int {
	return min(ceilDiv(items, fillerItemsPerTopic), fillerMaxTopics)
}

// fillerTopicsPerRequest is how many topics one stage-1 request asks for.
func fillerTopicsPerRequest(generation int) int {
	return min(max(int(fillerChunkShare*float64(generation))/fillerTopicTokens, fillerMinTopicsPerReq), fillerMaxTopics)
}

// fillerLanguages are the languages of shares with a positive share, in the
// order of probe.FillerLanguages.
func fillerLanguages(shares map[string]float64) []string {
	var langs []string
	for _, lang := range probe.FillerLanguages {
		if shares[lang] > 0 {
			langs = append(langs, lang)
		}
	}
	return langs
}

// resolveFillerPoolOptions fills the defaults and checks the bounds of
// opts; zero shares are dropped.
func resolveFillerPoolOptions(opts FillerPoolOptions, s *operation_setting.FingerprintSetting) (FillerPoolOptions, error) {
	opts.Items = cmp.Or(opts.Items, defaultFillerItems)
	opts.MaxUSD = cmp.Or(opts.MaxUSD, s.RegistrationMaxUSD)
	for _, b := range []struct {
		name     string
		ok       bool
		min, max any
	}{
		{"items", opts.Items >= minFillerItems && opts.Items <= maxFillerItems, minFillerItems, maxFillerItems},
		// NaN fails the comparison.
		{"max_usd", opts.MaxUSD > 0 && opts.MaxUSD <= maxRegistrationUSD, 0, maxRegistrationUSD},
	} {
		if !b.ok {
			return FillerPoolOptions{}, common.NewMessage("Registration option {{name}} must be between {{min}} and {{max}}",
				map[string]any{"name": b.name, "min": b.min, "max": b.max})
		}
	}
	refused := common.NewMessage(errFillerLanguages, map[string]any{"languages": strings.Join(probe.FillerLanguages, ", ")})
	shares := map[string]float64{}
	sum := 0.0
	for lang, share := range opts.Languages {
		if !slices.Contains(probe.FillerLanguages, lang) || !(share == 0 || share >= fillerLanguageMinShare && share <= 1) {
			return FillerPoolOptions{}, refused
		}
		if share > 0 {
			shares[lang] = share
			sum += share
		}
	}
	if len(shares) == 0 || math.Abs(sum-1) > fillerShareTolerance {
		return FillerPoolOptions{}, refused
	}
	opts.Languages = shares
	return opts, nil
}

// PlanFillerPool estimates the filler corpus generation of ref without
// calling any upstream. Options left zero take their defaults; s nil reads
// the current settings. The reference must be enabled and priced. Its Hash
// is what the administrator confirms; NewFillerPoolRun turns the confirmed
// plan into a run.
func PlanFillerPool(ref *model.FpReference, opts FillerPoolOptions, s *operation_setting.FingerprintSetting) (FillerPoolPlan, error) {
	if s == nil {
		s = operation_setting.GetFingerprintSetting()
	}
	// The working state and the items are sealed with the data key.
	if _, err := DataKey(); err != nil {
		return FillerPoolPlan{}, err
	}
	resolved, err := resolveFillerPoolOptions(opts, s)
	if err != nil {
		return FillerPoolPlan{}, err
	}
	settings := RegistrationSettings{
		Concurrency:              s.RegistrationConcurrency,
		RequestTimeoutSeconds:    s.RequestTimeoutSeconds,
		GenerationTimeoutSeconds: s.GenerationTimeoutSeconds,
	}
	return planFillerPool(ref, resolved, settings)
}

// planFillerPool is PlanFillerPool with resolved options and the settings
// given; a run recomputes its plan with it to check the confirmed hash.
func planFillerPool(ref *model.FpReference, opts FillerPoolOptions, settings RegistrationSettings) (FillerPoolPlan, error) {
	if settings.Concurrency < 1 || settings.RequestTimeoutSeconds < 1 || settings.GenerationTimeoutSeconds < 1 {
		return FillerPoolPlan{}, errors.New("fingerprint: registration settings must be positive")
	}
	if err := checkRegistrationSource(ref); err != nil {
		return FillerPoolPlan{}, err
	}
	profile, err := ReferenceProfileOf(ref)
	if err != nil {
		return FillerPoolPlan{}, err
	}
	plan := FillerPoolPlan{ReferenceID: ref.Id, ModelKey: ref.ModelKey, Options: opts, Settings: settings, MaxUSD: opts.MaxUSD,
		Steps: estimateFillerPool(ref, profile, opts)}
	for _, step := range plan.Steps {
		plan.Requests += step.Requests
		plan.InputTokens += step.InputTokens
		plan.OutputTokens += step.OutputTokens
		plan.CostUSD += step.CostUSD
	}
	plan.Hash, err = fillerPoolPlanHash(ref, opts, settings)
	return plan, err
}

// estimateFillerPool estimates the topic and item requests of a corpus.
func estimateFillerPool(ref *model.FpReference, profile ReferenceProfile, opts FillerPoolOptions) []PlanStep {
	generation := profile.Limits.Generation
	reasoning := int64(0)
	if profileReasons(profile) {
		reasoning = planGenerationReasoningTokens
	}
	perRequest := fillerTopicsPerRequest(generation)
	topics := PlanStep{Name: stepFillerTopics, Note: fmt.Sprintf(
		"About %d everyday topics per language, at most %d per request and about %d tokens each; a reply with too few usable topics is asked again up to twice (not included).",
		fillerTopicCount(opts.Items), perRequest, fillerTopicTokens)}
	for range fillerLanguages(opts.Languages) {
		n := fillerTopicCount(opts.Items)
		output := min(int64(min(n, perRequest)*fillerTopicTokens)+reasoning, int64(generation))
		addPlanRequests(&topics, ref, ceilDiv(n, perRequest), estimateTokens(probe.FillerTopicPrompt("en", perRequest)), output)
	}
	items := PlanStep{Name: "filler_items", Note: fmt.Sprintf(
		"%d messages in requests of one length bucket each (short, medium and long in the shares %.1f, %.1f and %.1f), about half the bucket's token bound per message; invalid or duplicate messages are dropped, not asked again.",
		opts.Items, probe.FillerLengths[0].Share, probe.FillerLengths[1].Share, probe.FillerLengths[2].Share)}
	base := estimateTokens(probe.FillerItemsPrompt(nil))
	for _, c := range fillerChunks(opts.Items, generation) {
		output := min(int64(c.items*c.length.MaxTokens/2)+reasoning, int64(generation))
		addPlanRequests(&items, ref, 1, base+int64(c.items*fillerSpecTokens), output)
	}
	return []PlanStep{topics, items}
}

// fillerPoolPlanHash is the hex SHA-256 of the canonical JSON of what a
// filler pool plan depends on.
func fillerPoolPlanHash(ref *model.FpReference, opts FillerPoolOptions, settings RegistrationSettings) (string, error) {
	canonical, err := CanonicalJSON(struct {
		Kind      string               `json:"kind"`
		Reference planReference        `json:"reference"`
		Options   FillerPoolOptions    `json:"options"`
		Settings  RegistrationSettings `json:"settings"`
	}{model.FpRunKindFillerPool, planReferenceOf(ref), opts, settings})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}

// NewFillerPoolRun returns the pending run (kind filler_pool, budget line
// filler_pool) of a confirmed plan. The caller inserts it with
// model.CreateFpRun and starts the fingerprint_register system task with
// its id.
func NewFillerPoolRun(ref *model.FpReference, plan FillerPoolPlan) (*model.FpRun, error) {
	if ref == nil || ref.Id != plan.ReferenceID || plan.Hash == "" {
		return nil, errors.New("fingerprint: the plan does not belong to this reference")
	}
	opts := plan.Options
	progress := RegistrationProgress{
		PlanHash:         plan.Hash,
		DiscriminatorIDs: []int64{},
		Options:          FillerPoolRegistrationOptions(plan.MaxUSD),
		Settings:         plan.Settings,
		Completed:        []string{},
		Steps:            []RegistrationStep{},
		Filler:           &opts,
	}
	text, err := common.Marshal(progress)
	if err != nil {
		return nil, err
	}
	return &model.FpRun{
		Kind:        model.FpRunKindFillerPool,
		ModelKey:    ref.ModelKey,
		ReferenceId: ref.Id,
		Status:      model.FpRunStatusPending,
		Progress:    string(text),
		BudgetLine:  model.FpBudgetLineFillerPool,
		CreatedAt:   CurrentDeps().Now().Unix(),
		LogIndex:    model.FpLogIndexNone,
	}, nil
}

// FillerPoolRegistrationOptions are the registration options a filler pool
// run stores (its budget only), as its task payload copies them.
func FillerPoolRegistrationOptions(maxUSD float64) RegistrationOptions {
	return RegistrationOptions{Layers: []string{LayerFiller}, KBFDomains: []string{}, MaxUSD: maxUSD}
}

// RunFillerPool executes the filler pool run runID: it loads the confirmed
// plan, checks that the reference is unchanged, and runs the steps not
// committed yet, reporting progress in requests against the plan's
// estimate. A generation that reaches max_usd stops and keeps what it
// stored. On success the run's draft corpus waits for root's spot check;
// on failure the run is failed (cancelled when ctx was cancelled) and the
// committed items are kept; running it again resumes, unless root has
// discarded the draft since. A run that already succeeded is left alone.
func RunFillerPool(ctx context.Context, runID int64, progress func(done, total int)) (err error) {
	run, err := model.GetFpRun(runID)
	if err != nil {
		return err
	}
	if run.Kind != model.FpRunKindFillerPool {
		return fmt.Errorf("fingerprint: run %d is not a filler corpus generation", runID)
	}
	if run.Status == model.FpRunStatusSucceeded {
		return nil
	}
	r := &registrationRun{ctx: ctx, deps: CurrentDeps(), run: run, report: progress}
	defer func() {
		if p := recover(); p != nil {
			common.SysError(common.LogText("fingerprint filler pool run %d panicked: %T\n%s", runID, p, string(debug.Stack())))
			err = r.fail(common.NewMessage("The registration stopped because of an internal error"))
		}
	}()
	if err := r.prepareFiller(); err != nil {
		return r.fail(err)
	}
	for _, step := range []func() error{r.stepFillerTopics, r.stepFillerItems, r.stepFillerShuffle, r.stepFillerSeal, r.finishFiller} {
		if err := step(); err != nil {
			return r.fail(err)
		}
	}
	return nil
}

// prepareFiller loads the run's plan and state, checks that the reference
// did not change since the plan was confirmed, builds its executor and
// marks the run running.
func (r *registrationRun) prepareFiller() error {
	if _, err := DataKey(); err != nil {
		return err
	}
	if err := common.UnmarshalJsonStr(r.run.Progress, &r.progress); err != nil {
		return fmt.Errorf("fingerprint: decode the progress of run %d: %w", r.run.Id, err)
	}
	if r.progress.Filler == nil {
		return fmt.Errorf("fingerprint: run %d has no filler pool options", r.run.Id)
	}
	// A corpus root reviewed or retired ends its generation: a resume never
	// adds to it, and its working state may already be wiped.
	var corpora []model.FpFillerCorpus
	if err := model.DB.Where("run_id = ?", r.run.Id).Find(&corpora).Error; err != nil {
		return err
	}
	for _, c := range corpora {
		if c.Status != model.FpFillerStatusDraft {
			return common.NewMessage(errFillerNotReviewable, map[string]any{"id": c.CorpusId})
		}
	}
	if r.run.LayerResults != "" {
		plain, err := Open(string(r.run.LayerResults))
		if err != nil {
			return err
		}
		if err := common.Unmarshal(plain, &r.state); err != nil {
			return fmt.Errorf("fingerprint: decode the state of run %d: %w", r.run.Id, err)
		}
	}
	if r.state.Answered == nil {
		r.state.Answered = map[string][]string{}
	}
	if r.state.Fallback == nil {
		r.state.Fallback = map[string]bool{}
	}
	if r.state.Filler == nil {
		r.state.Filler = &fillerPoolState{}
	}
	f := r.state.Filler
	if f.ByLanguage == nil {
		f.ByLanguage = map[string]int{}
	}
	if f.Dropped == nil {
		f.Dropped = map[string]int{}
	}
	runID := r.run.Id
	r.budget = &registrationBudget{
		maxUSD: r.progress.Options.MaxUSD, spentUSD: r.run.CostEstimate, ceiling: r.run.CostEstimate, tokens: r.run.TokensUsed,
		persist: func(usd float64) error { return model.RaiseFpRunCostEstimate(runID, usd) },
	}
	r.doneRequests = r.progress.Requests

	changed := common.NewMessage("The estimate has changed, please review it again")
	ref, err := model.GetFpReference(r.run.ReferenceId)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return changed
	}
	if err != nil {
		return err
	}
	plan, err := planFillerPool(ref, *r.progress.Filler, r.progress.Settings)
	if err != nil {
		return err
	}
	if plan.Hash != r.progress.PlanHash {
		return changed
	}
	r.plan = RegistrationPlan{ReferenceID: plan.ReferenceID, ModelKey: plan.ModelKey, Requests: plan.Requests, MaxUSD: plan.MaxUSD, Hash: plan.Hash}
	if r.target, err = r.newSource(ref, sourceTarget); err != nil {
		return err
	}
	common.SysLog(common.LogText("fingerprint filler pool run %d: started", r.run.Id))
	return r.markRunning()
}

// fillerBudgetExhausted reports whether err is the registration budget's
// refusal, which ends the generation of items instead of failing the run.
func fillerBudgetExhausted(err error) bool {
	var message *common.Message
	return errors.As(err, &message) && message.Key == "The registration budget of {{max}} USD is exhausted"
}

// stepFillerTopics asks for the sealed topic list of every language (stage
// 1) and creates the draft corpus row with it.
func (r *registrationRun) stepFillerTopics() error {
	if r.done(stepFillerTopics) {
		return nil
	}
	r.begin(stepFillerTopics)
	opts := r.progress.Filler
	f := r.state.Filler
	f.CorpusID = "filler-" + randomHex(fillerCorpusIDBytes)
	f.Topics = map[string][]probe.FillerTopic{}
	need := fillerTopicCount(opts.Items)
	perRequest := fillerTopicsPerRequest(r.target.own.Limits.Generation)
	var rows []model.FpProbeResult
	for _, lang := range fillerLanguages(opts.Languages) {
		seen := map[string]bool{}
		var topics []probe.FillerTopic
		for attempt := 0; attempt < fillerTopicAttempts && len(topics) < need; attempt++ {
			ask := need - len(topics)
			calls := make([]probeCall, ceilDiv(ask, perRequest))
			for i := range calls {
				calls[i] = r.target.newCall(probe.FillerTopicPrompt(lang, min(perRequest, ask-i*perRequest)), limitGeneration, false, true)
			}
			outs, err := r.runCalls(calls)
			if err != nil {
				return err
			}
			for i := range outs {
				text, ok := generationText(outs[i])
				kept := 0
				if ok {
					for _, t := range probe.ParseFillerTopics(text) {
						key := probe.NormalizeFillerText(t.Topic)
						if seen[key] || len(topics) >= need {
							continue
						}
						seen[key] = true
						topics = append(topics, t)
						kept++
					}
				}
				row := r.resultRow(LayerFiller, sourceFillerTopics, lang, attempt, i, 0, outs[i])
				row.Valid, row.AnswerNorm = kept > 0, strconv.Itoa(kept)
				rows = append(rows, row)
			}
		}
		if len(topics) == 0 {
			return common.NewMessage(errFillerNoTopics, map[string]any{"count": 0, "language": lang})
		}
		f.Topics[lang] = topics
	}
	languages, err := common.Marshal(opts.Languages)
	if err != nil {
		return err
	}
	corpus := &model.FpFillerCorpus{CorpusId: f.CorpusID, Status: model.FpFillerStatusDraft, RunId: r.run.Id, ReferenceId: r.run.ReferenceId,
		Languages: string(languages), CreatedAt: r.now()}
	return r.commitStep(stepFillerTopics, stepCommit{rows: rows, also: func(tx *gorm.DB) error {
		return model.CreateFpFillerCorpusTx(tx, corpus)
	}})
}

// stepFillerItems generates the items chunk by chunk (stage 2), at most
// fillerChunksPerStep requests per committed step. Reaching max_usd ends the
// generation with what was stored.
func (r *registrationRun) stepFillerItems() error {
	f := r.state.Filler
	digestKey, err := fillerDigestKey()
	if err != nil {
		return err
	}
	chunks := fillerChunks(r.progress.Filler.Items, r.target.own.Limits.Generation)
	for i := 0; i*fillerChunksPerStep < len(chunks); i++ {
		step := fmt.Sprintf("filler_g%04d", i+1)
		if r.done(step) {
			continue
		}
		if f.BudgetStopped {
			return nil
		}
		r.begin(step)
		group := chunks[i*fillerChunksPerStep : min((i+1)*fillerChunksPerStep, len(chunks))]
		items, rows, stopped, err := r.fillerGroup(group, digestKey)
		if err != nil {
			return err
		}
		f.BudgetStopped = stopped
		if err := r.commitStep(step, stepCommit{rows: rows, also: func(tx *gorm.DB) error {
			return model.InsertFpFillerItemsTx(tx, items)
		}}); err != nil {
			return err
		}
		if stopped {
			common.SysLog(common.LogText("fingerprint filler pool run %d: the budget is used up; %d items kept", r.run.Id, f.Stored))
			return nil
		}
	}
	return nil
}

// fillerGroup sends one step's chunk requests and returns the valid, unique
// items as sealed rows with their provisional idx, the counts-only probe
// results, and whether the budget stopped the requests.
func (r *registrationRun) fillerGroup(group []fillerChunk, digestKey []byte) ([]model.FpFillerItem, []model.FpProbeResult, bool, error) {
	f := r.state.Filler
	opts := r.progress.Filler
	rng := newSecretRand()
	langs := fillerLanguages(opts.Languages)
	specs := make([][]probe.FillerSpec, len(group))
	calls := make([]probeCall, len(group))
	for i, c := range group {
		specs[i] = make([]probe.FillerSpec, c.items)
		for j := range specs[i] {
			specs[i][j] = drawFillerSpec(langs, opts.Languages, f.Topics, c.length, rng)
		}
		calls[i] = r.target.newCall(probe.FillerItemsPrompt(specs[i]), limitGeneration, false, true)
	}
	outs, err := r.runCalls(calls)
	stopped := fillerBudgetExhausted(err)
	if err != nil && !stopped {
		return nil, nil, false, err
	}
	type candidate struct {
		item   FillerItem
		digest string
	}
	var candidates []candidate
	var rows []model.FpProbeResult
	for i := range outs {
		text, ok := generationText(outs[i])
		var lines []probe.FillerLine
		if ok {
			lines = probe.ParseFillerLines(text, len(specs[i]))
		}
		f.Dropped["missing"] += len(specs[i]) - len(lines)
		kept := 0
		for _, line := range lines {
			spec := specs[i][line.I-1]
			message := line.U
			if reason := probe.ValidateFillerItem(message, spec.Lang); reason != "" {
				f.Dropped[reason]++
				continue
			}
			// The digest is of the generated text: a surface change must not
			// make a duplicate look new.
			digest := fillerDigest(digestKey, message)
			message = probe.FillerSurface(message, spec.Lang, rng)
			if reason := probe.ValidateFillerItem(message, spec.Lang); reason != "" {
				f.Dropped[reason]++
				continue
			}
			item := FillerItem{Lang: spec.Lang, Text: message}
			if lines := probe.FillerSystemLines[spec.Lang]; rng.Float64() < probe.FillerSystemShare && len(lines) > 0 {
				item.System = lines[rng.IntN(len(lines))]
			}
			candidates = append(candidates, candidate{item: item, digest: digest})
			kept++
		}
		if outs[i].resp.Status != 0 || outs[i].err != nil {
			row := r.resultRow(LayerFiller, sourceFillerItems, group[i].length.ID, 0, len(specs[i]), 0, outs[i])
			row.Valid, row.AnswerNorm = kept > 0, strconv.Itoa(kept)
			rows = append(rows, row)
		}
	}
	digests := make([]string, len(candidates))
	for i, c := range candidates {
		digests[i] = c.digest
	}
	existing, err := model.FpFillerDigestsExist(digests)
	if err != nil {
		return nil, nil, false, err
	}
	var items []model.FpFillerItem
	for _, c := range candidates {
		if existing[c.digest] {
			f.Dropped["duplicate"]++
			continue
		}
		existing[c.digest] = true
		plain, err := common.Marshal(c.item)
		if err != nil {
			return nil, nil, false, err
		}
		sealed, err := Seal(plain)
		if err != nil {
			return nil, nil, false, err
		}
		f.Stored++
		f.ByLanguage[c.item.Lang]++
		items = append(items, model.FpFillerItem{CorpusId: f.CorpusID, Idx: -f.Stored, Digest: c.digest, Content: sealed})
	}
	return items, rows, stopped, nil
}

// drawFillerSpec draws the spec of one item of length bucket length from
// r: a language by the plan's shares, a topic of that language, a task
// kind, a register and an answer size.
func drawFillerSpec(langs []string, shares map[string]float64, topics map[string][]probe.FillerTopic, length probe.FillerLength, r *mrand.Rand) probe.FillerSpec {
	lang := langs[len(langs)-1]
	x := r.Float64()
	for _, l := range langs {
		if x < shares[l] {
			lang = l
			break
		}
		x -= shares[l]
	}
	spec := probe.FillerSpec{Lang: lang, Length: length.ID,
		Kind:     probe.FillerKinds[r.IntN(len(probe.FillerKinds))],
		Register: probe.FillerRegisters[r.IntN(len(probe.FillerRegisters))],
		Answer:   probe.FillerAnswerSizes[len(probe.FillerAnswerSizes)-1].ID}
	if list := topics[lang]; len(list) > 0 {
		spec.Topic = list[r.IntN(len(list))]
	}
	y := r.Float64()
	for _, a := range probe.FillerAnswerSizes {
		if y < a.Share {
			spec.Answer = a.ID
			break
		}
		y -= a.Share
	}
	return spec
}

// fillerDigestKey is the subkey of the item digests, derived from the data
// key.
func fillerDigestKey() ([]byte, error) {
	key, err := DataKey()
	if err != nil {
		return nil, err
	}
	return hkdf.Key(sha256.New, key, nil, fillerDigestLabel, 32)
}

// fillerDigest is the digest of an item: the first 8 bytes, in hex, of the
// HMAC-SHA256 of its normalized text under key.
func fillerDigest(key []byte, text string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(probe.NormalizeFillerText(text)))
	return hex.EncodeToString(mac.Sum(nil)[:8])
}

// stepFillerShuffle draws the key of the corpus's item order and commits it
// before any item is renumbered, so a resumed seal renumbers the same way.
func (r *registrationRun) stepFillerShuffle() error {
	if r.done(stepFillerShuffle) {
		return nil
	}
	r.begin(stepFillerShuffle)
	f := r.state.Filler
	if f.Stored == 0 {
		return common.NewMessage(errFillerNoItems, map[string]any{"count": 0, "min": 1})
	}
	key := newFillerShuffleKey()
	f.ShuffleKey = hex.EncodeToString(key[:])
	return r.commitStep(stepFillerShuffle, stepCommit{})
}

// stepFillerSeal gives the stored items their final idx 0..n-1 in the order
// the shuffle key draws, then sets the corpus's item count; the corpus
// stays a draft for root's spot check.
func (r *registrationRun) stepFillerSeal() error {
	if r.done(stepFillerSeal) {
		return nil
	}
	r.begin(stepFillerSeal)
	f := r.state.Filler
	key, err := hex.DecodeString(f.ShuffleKey)
	if err != nil || len(key) != 32 {
		return &storedDataError{fmt.Errorf("fingerprint: run %d has no shuffle key", r.run.Id)}
	}
	order := mrand.New(mrand.NewChaCha8([32]byte(key))).Perm(f.Stored)
	for from := 0; from < f.Stored; from += fillerRenumberBatch {
		to := min(from+fillerRenumberBatch, f.Stored)
		err := model.DB.Transaction(func(tx *gorm.DB) error {
			for k := from; k < to; k++ {
				if err := model.RenumberFpFillerItemTx(tx, f.CorpusID, -(k + 1), order[k]); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return r.commitStep(stepFillerSeal, stepCommit{also: func(tx *gorm.DB) error {
		_, err := model.SetFpFillerCorpusStatusTx(tx, f.CorpusID, []string{model.FpFillerStatusDraft}, model.FpFillerStatusDraft,
			map[string]any{"item_count": f.Stored, "next_index": 0})
		return err
	}})
}

// finishFiller marks the run succeeded with its corpus and counts, wipes
// its sealed working state (the topic list is no longer needed once the
// corpus is sealed) and asks root for the spot check.
func (r *registrationRun) finishFiller() error {
	f := r.state.Filler
	r.progress.Current = ""
	r.progress.FillerResult = &FillerPoolResult{CorpusID: f.CorpusID, Items: f.Stored, ByLanguage: maps.Clone(f.ByLanguage),
		Dropped: maps.Clone(f.Dropped), BudgetStopped: f.BudgetStopped}
	progressText, err := common.Marshal(r.progress)
	if err != nil {
		return err
	}
	usd, tokens := r.budget.totals()
	if err := model.UpdateFpRun(r.run.Id, map[string]any{
		"status":        model.FpRunStatusSucceeded,
		"finished_at":   r.now(),
		"error":         "",
		"progress":      string(progressText),
		"layer_results": "",
		"cost_estimate": usd,
		"tokens_used":   tokens,
	}); err != nil {
		return err
	}
	if r.report != nil {
		total := max(r.plan.Requests, r.doneRequests, 1)
		r.report(total, total)
	}
	common.SysLog(common.LogText("fingerprint filler pool run %d: succeeded with %d items in draft corpus %s awaiting review (%.4f USD)",
		r.run.Id, f.Stored, f.CorpusID, usd))
	if pending, err := fillerReviewsPending(); err == nil && pending > 0 {
		if _, err := NotifyRoot(NoticeFillerReviewPending, "fillers_review", map[string]any{"Count": pending}); err != nil {
			common.SysError(common.LogText("fingerprint filler_review_pending notice of run %d could not be sent: %v", r.run.Id, err))
		}
	}
	return nil
}

// fillerReviewsPending counts the draft corpora awaiting review.
func fillerReviewsPending() (int, error) {
	corpora, err := model.ListFpFillerCorpora()
	if err != nil {
		return 0, err
	}
	n := 0
	for i := range corpora {
		awaits, err := fillerAwaitsReview(&corpora[i])
		if err != nil {
			return 0, err
		}
		if awaits {
			n++
		}
	}
	return n, nil
}

// fillerAwaitsReview reports whether corpus c is a draft whose generation
// finished: its items sealed (item_count set) by a run that succeeded, or
// whose run is gone. A run that is pending or still running (its node may
// have stopped after the seal) would write its sealed working state back
// after a review wiped it, so its draft waits until the run is resumed to
// its end.
func fillerAwaitsReview(c *model.FpFillerCorpus) (bool, error) {
	if c.Status != model.FpFillerStatusDraft || c.ItemCount <= 0 {
		return false, nil
	}
	status, err := fillerGenerationStatus(c)
	return err == nil && (status == "" || status == model.FpRunStatusSucceeded), err
}

// fillerGenerationStatus is the status of the run that generated corpus c,
// "" when there is none.
func fillerGenerationStatus(c *model.FpFillerCorpus) (string, error) {
	if c.RunId <= 0 {
		return "", nil
	}
	run, err := model.GetFpRun(c.RunId)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return run.Status, nil
}

// FillerCorpusView is a corpus as GET fillers lists it: no item text.
type FillerCorpusView struct {
	CorpusID    string             `json:"corpus_id"`
	Status      string             `json:"status"`
	ItemCount   int                `json:"item_count"`
	ItemsLeft   int                `json:"items_left"`
	Languages   map[string]float64 `json:"languages"`
	ReferenceID int64              `json:"reference_id"`
	RunID       int64              `json:"run_id"`
	CreatedAt   int64              `json:"created_at"`
	ReviewedAt  int64              `json:"reviewed_at"`
	ActivatedAt int64              `json:"activated_at"`
	RetiredAt   int64              `json:"retired_at"`
}

// ListFillerCorpora lists every filler corpus without its items.
func ListFillerCorpora() ([]FillerCorpusView, error) {
	corpora, err := model.ListFpFillerCorpora()
	if err != nil {
		return nil, err
	}
	views := make([]FillerCorpusView, 0, len(corpora))
	for _, c := range corpora {
		v := FillerCorpusView{CorpusID: c.CorpusId, Status: c.Status, ItemCount: c.ItemCount, Languages: map[string]float64{},
			ReferenceID: c.ReferenceId, RunID: c.RunId, CreatedAt: c.CreatedAt, ReviewedAt: c.ReviewedAt, ActivatedAt: c.ActivatedAt,
			RetiredAt: c.RetiredAt}
		if c.Status == model.FpFillerStatusActive {
			v.ItemsLeft = max(c.ItemCount-c.NextIndex, 0)
		}
		if c.Languages != "" {
			if err := common.UnmarshalJsonStr(c.Languages, &v.Languages); err != nil {
				return nil, &storedDataError{fmt.Errorf("fingerprint: decode the languages of filler corpus %s: %w", c.CorpusId, err)}
			}
		}
		views = append(views, v)
	}
	return views, nil
}

// FillerReview is a draft corpus awaiting its spot check: a random sample
// of its decrypted items and its item count per language (root only; never
// logged, never cached).
type FillerReview struct {
	CorpusID   string         `json:"corpus_id"`
	ItemCount  int            `json:"item_count"`
	ByLanguage map[string]int `json:"by_language"`
	Items      []FillerItem   `json:"items"`
}

// reviewableFillerCorpus is the corpus corpusID when it is a draft whose
// generation finished (fillerAwaitsReview), else the refusal. For a
// discard it may also be a draft its run never sealed: one whose run
// failed or was cancelled after storing items, which nothing else would
// ever remove.
func reviewableFillerCorpus(corpusID string, discard bool) (*model.FpFillerCorpus, error) {
	c, err := model.GetFpFillerCorpus(corpusID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, common.NewMessage(errFillerNotFound, map[string]any{"id": corpusID})
	}
	if err != nil {
		return nil, err
	}
	awaits, err := fillerAwaitsReview(c)
	if err != nil {
		return nil, err
	}
	if !awaits && discard && c.Status == model.FpFillerStatusDraft {
		status, err := fillerGenerationStatus(c)
		if err != nil {
			return nil, err
		}
		awaits = status != model.FpRunStatusPending && status != model.FpRunStatusRunning
	}
	if !awaits {
		return nil, common.NewMessage(errFillerNotReviewable, map[string]any{"id": corpusID})
	}
	return c, nil
}

// GetFillerReview returns fillerReviewSample items of the draft corpus
// corpusID drawn with crypto/rand, and its counts per language from its
// generation run.
func GetFillerReview(corpusID string) (*FillerReview, error) {
	c, err := reviewableFillerCorpus(corpusID, false)
	if err != nil {
		return nil, err
	}
	idxs := newSecretRand().Perm(c.ItemCount)[:min(fillerReviewSample, c.ItemCount)]
	slices.Sort(idxs)
	rows, err := model.LoadFpFillerItems(c.CorpusId, idxs)
	if err != nil {
		return nil, err
	}
	review := &FillerReview{CorpusID: c.CorpusId, ItemCount: c.ItemCount, ByLanguage: map[string]int{}, Items: make([]FillerItem, 0, len(rows))}
	for _, row := range rows {
		item, err := openFillerItem(row)
		if err != nil {
			return nil, err
		}
		review.Items = append(review.Items, item)
	}
	if run, err := model.GetFpRun(c.RunId); err == nil {
		var progress RegistrationProgress
		if common.UnmarshalJsonStr(run.Progress, &progress) == nil && progress.FillerResult != nil {
			review.ByLanguage = progress.FillerResult.ByLanguage
		}
	}
	return review, nil
}

// ReviewFillerCorpus applies root's (user reviewer's) decision on the draft
// corpus corpusID: approve activates it, otherwise it is discarded and the
// maintenance wipes its items. Either way the topic list of its generation
// run is wiped, and the run is never resumed. A draft whose generation
// failed or was cancelled before its items were sealed can only be
// discarded.
func ReviewFillerCorpus(corpusID string, approve bool, reviewer int) error {
	if _, err := reviewableFillerCorpus(corpusID, !approve); err != nil {
		return err
	}
	now := CurrentDeps().Now().Unix()
	status, fields := model.FpFillerStatusDiscarded, map[string]any{"reviewed_at": now, "reviewed_by": reviewer, "retired_at": now}
	if approve {
		status, fields = model.FpFillerStatusActive, map[string]any{"reviewed_at": now, "reviewed_by": reviewer, "activated_at": now}
	}
	err := model.DB.Transaction(func(tx *gorm.DB) error {
		moved, err := model.SetFpFillerCorpusStatusTx(tx, corpusID, []string{model.FpFillerStatusDraft}, status, fields)
		if err != nil {
			return err
		}
		if !moved {
			return common.NewMessage(errFillerNotReviewable, map[string]any{"id": corpusID})
		}
		return wipeFillerRecipeTx(tx, corpusID)
	})
	if err != nil {
		return err
	}
	common.SysLog(common.LogText("fingerprint filler corpus %s %s by user %d", corpusID, status, reviewer))
	return nil
}

// RetireFillerCorpus retires the active corpus corpusID now: no run takes
// items from it any more, and the maintenance wipes them once no unfinished
// run holds one unsent.
func RetireFillerCorpus(corpusID string) error {
	if _, err := model.GetFpFillerCorpus(corpusID); errors.Is(err, gorm.ErrRecordNotFound) {
		return common.NewMessage(errFillerNotFound, map[string]any{"id": corpusID})
	} else if err != nil {
		return err
	}
	retired, err := retireFillerCorpus(corpusID, []string{model.FpFillerStatusActive}, CurrentDeps().Now().Unix())
	if err != nil {
		return err
	}
	if !retired {
		return common.NewMessage(errFillerNotActive, map[string]any{"id": corpusID})
	}
	return nil
}
