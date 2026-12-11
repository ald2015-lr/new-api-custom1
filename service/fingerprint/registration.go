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
	"maps"
	"math/rand/v2"
	"runtime/debug"
	"slices"
	"strconv"
	"sync"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/judge"
	"github.com/QuantumNous/new-api/service/fingerprint/probe"

	"gorm.io/gorm"
)

// Registration builds the baseline of one reference source (spec §8.1).
// An administrator plans it (PlanRegistration: the estimate,
// no upstream call), confirms the plan by its hash, and the system task
// fingerprint_register runs it (NewRegistrationRun, then RunRegistration).
//
// A run works through named steps. Each step commits its probe results, any
// new probe batches, the sealed working state and the progress in one
// transaction, so a crash loses at most the step in flight and running the
// same run again resumes after the last committed step. The working state
// (KBF candidates with their subjects, FC prompts, ...) holds secret probe
// content, so it is stored sealed (Seal) in fp_runs.layer_results; the
// progress in fp_runs.progress is public.
//
// A run uses the procedure of the method version that was active when it
// was planned (sample sizes, passes, rules: MethodDefinition.Suite) and the
// operational settings captured in the plan (RegistrationSettings), so that
// what runs is what the administrator confirmed.

// Registration layers (RegistrationOptions.Layers) in the order a plan lists
// them, which its hash covers. A run takes FC before KBF (RunRegistration).
var registrationLayers = []string{LayerL1, LayerKBF, LayerFC, LayerL3, LayerL0, LayerFraming}

// Names of the steps that are not per round, pass or question.
const (
	stepKBFSelect   = "kbf_select"
	stepKBFSelf     = "kbf_self"
	stepFCGenerate  = "fc_generate"
	stepL3          = "l3"
	stepL0          = "l0"
	stepFraming     = LayerFraming
	stepFinalize    = "finalize"
	stepCalibration = "calibration"
)

// Probe-result sources (FpProbeResult.Source) of a registration. Sources of
// one reference are prefixed with its key ("target" or "disc_<id>").
const (
	sourceTarget       = "target"
	sourceGeneration   = "generation"
	sourceSelection    = "sel_"
	sourceSelf         = "self"
	sourceFresh        = "fresh"
	sourceSubstitute   = "subst_"
	sourceFCDerivation = "derivation"
	sourceFCReference  = "reference"
	sourceFCHoldout    = "holdout"
)

const (
	// maxRecentSteps bounds the step totals kept in the public progress
	// (fp_runs.progress is a text column).
	maxRecentSteps = 64
	// maxRunErrorRunes bounds the error stored on a failed run.
	maxRunErrorRunes = 2000
	// How an L1 vector was measured (BaselineL1.Method).
	l1MethodCount = "count_endpoint"
	l1MethodUsage = "usage"
	// l0VerdictNotRun is the L0 verdict of a source phase 1 does not check.
	l0VerdictNotRun = "not_run_phase1"
)

// RegistrationOptions choose what a registration builds. Zero values take
// the defaults: every layer (framing only for an OpenAI reference on the
// chat protocol), the KBF domains enabled by default, the method's KBF
// target and FC questions per batch, and the registration_max_usd setting.
// A plan carries them resolved.
type RegistrationOptions struct {
	// Layers is a subset of l1, kbf, fc, l3, l0 and framing (the measured
	// chat token framing, dp §7.3, available for OpenAI references only).
	Layers []string `json:"layers"`
	// KBFDomains are ids of the method's KBF domains.
	KBFDomains     []string `json:"kbf_domains"`
	KBFTargetItems int      `json:"kbf_target_items"`
	FCQuestions    int      `json:"fc_questions"`
	MaxUSD         float64  `json:"max_usd"`
}

// RegistrationSettings are the operational settings a registration runs
// with. They decide how the bank is searched for, not how audits are
// judged, so they are not part of the method; they are captured when the
// plan is made and fixed when it is confirmed. Every request runs under a
// context deadline: GenerationTimeoutSeconds for a KBF or FC generation
// request, RequestTimeoutSeconds for any other.
type RegistrationSettings struct {
	KBFGenerationPerRequest  int `json:"kbf_generation_per_request"`
	KBFMaxGenerationRounds   int `json:"kbf_max_generation_rounds"`
	Concurrency              int `json:"registration_concurrency"`
	RequestTimeoutSeconds    int `json:"request_timeout_seconds"`
	GenerationTimeoutSeconds int `json:"generation_timeout_seconds"`
}

// PlanStep is the estimate of one part of a registration. Note states the
// assumptions behind the numbers.
type PlanStep struct {
	Name         string  `json:"name"`
	Requests     int     `json:"requests"`
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	CostUSD      float64 `json:"cost_usd"`
	Note         string  `json:"note"`
}

// RegistrationPlan is the estimate an administrator confirms. Hash covers
// the reference and discriminator rows, the resolved options, the settings
// and the method version, so a confirmation is refused once any of them
// changed. Activates says whether the baseline becomes active, superseding
// the active baseline of the same model and source type: only a
// registration that builds the l1, kbf and fc layers can, any other ends
// with a partial baseline. A registration that activates still ends
// partial when no honest simulated audit of its calibration passes.
type RegistrationPlan struct {
	ReferenceID      int64                `json:"reference_id"`
	ModelKey         string               `json:"model_key"`
	MethodVersion    string               `json:"method_version"`
	DiscriminatorIDs []int64              `json:"discriminator_ids"`
	Options          RegistrationOptions  `json:"options"`
	Settings         RegistrationSettings `json:"settings"`
	Activates        bool                 `json:"activates"`
	Steps            []PlanStep           `json:"steps"`
	Requests         int                  `json:"requests"`
	InputTokens      int64                `json:"input_tokens"`
	OutputTokens     int64                `json:"output_tokens"`
	CostUSD          float64              `json:"cost_usd"`
	MaxUSD           float64              `json:"max_usd"`
	Hash             string               `json:"hash"`
	// FCQuestionsPerBatch is the FC batch size of the active method
	// (Suite.FC.QuestionsPerBatch), and FCBatchesMax the FC batches the plan's
	// fc_questions yield when no question is dropped (PartitionBatchItems with
	// the method's FCMinQuestions; 0 without the FC layer). Neither is part
	// of the hash: the method's suite hash covers the batch size.
	FCQuestionsPerBatch int `json:"fc_questions_per_batch"`
	FCBatchesMax        int `json:"fc_batches_max"`

	// kbfRoundUSD and postRoundUSD let a run decide whether another KBF
	// generation round still fits the budget. postRoundUSD estimates the
	// steps that run after the rounds; the run counts the ones before them
	// (L1 and FC) at what they actually cost.
	kbfRoundUSD  float64
	postRoundUSD float64
}

// RegistrationProgress is the public progress of a registration run
// (fp_runs.progress): what was confirmed, the step running now, every
// completed step by name with the requests they sent, and the totals of the
// most recent completed steps.
type RegistrationProgress struct {
	PlanHash         string               `json:"plan_hash"`
	DiscriminatorIDs []int64              `json:"discriminator_ids"`
	Options          RegistrationOptions  `json:"options"`
	Settings         RegistrationSettings `json:"settings"`
	Current          string               `json:"current,omitempty"`
	Completed        []string             `json:"completed"`
	Requests         int                  `json:"requests"`
	Steps            []RegistrationStep   `json:"steps"`
	// Lineup holds the resolved options of a LINEUP pool generation (run
	// kind lineup_pool); Options then carries its budget only.
	Lineup *LineupPoolOptions `json:"lineup,omitempty"`
	// Filler holds the resolved options of a filler corpus generation (run
	// kind filler_pool), and FillerResult its corpus and counts once it
	// succeeded; Options then carries its budget only.
	Filler       *FillerPoolOptions `json:"filler,omitempty"`
	FillerResult *FillerPoolResult  `json:"filler_result,omitempty"`
	// Settled is what the settlements of the run booked into the
	// registration pool before its last resume (SettleRun books only the
	// rest).
	Settled *PoolCharge `json:"settled,omitempty"`
	// ErrorMessage is the run's error as a console message (key and
	// params), which the console translates; fp_runs.error keeps its
	// English text for the server log. It is set on a run that failed with
	// a console message, and on a run that succeeded with its baseline left
	// partial by the calibration acceptance gate; a resume clears it.
	ErrorMessage *common.Message `json:"error_message,omitempty"`
}

// RegistrationStep is one completed step of a run.
type RegistrationStep struct {
	Name         string  `json:"name"`
	Requests     int     `json:"requests"`
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	CostUSD      float64 `json:"cost_usd"`
	FinishedAt   int64   `json:"finished_at"`
}

// BaselineData is the registered behaviour of a reference source
// (fp_baselines.data). It holds no secret probe content: KBF items and FC
// prompts and categories stay in their sealed batches, and FC counts are
// stored in the batch's category order.
type BaselineData struct {
	ModelKey       string                  `json:"model_key"`
	SourceType     string                  `json:"source_type"`
	Vendor         string                  `json:"vendor"`
	Protocol       Protocol                `json:"protocol"`
	MethodVersion  string                  `json:"method_version"`
	RunID          int64                   `json:"run_id"`
	Profile        ReferenceProfile        `json:"profile"`
	L1             *BaselineL1             `json:"l1,omitempty"`
	KBF            *BaselineKBF            `json:"kbf,omitempty"`
	FC             *BaselineFC             `json:"fc,omitempty"`
	L3             *BaselineL3             `json:"l3,omitempty"`
	L0             *BaselineL0             `json:"l0,omitempty"`
	Discriminators []BaselineDiscriminator `json:"discriminators"`
}

// BaselineL1 is the L1 vector of a reference: how it was measured
// (count_endpoint or usage), its tokenizer family (the vendor until a model
// profile table exists) and the input tokens of each L1 string. Error is set
// instead of Vector when a discriminator's measurement failed.
type BaselineL1 struct {
	Method string         `json:"method"`
	Family string         `json:"family"`
	Vector judge.L1Vector `json:"vector,omitempty"`
	Error  string         `json:"error,omitempty"`
}

// BaselineKBF summarizes the KBF bank: its batches, how the items were
// selected (KnownSkipped counts the generated entries dropped because an
// earlier bank of the model holds them), the self-agreement p0 (spec §7.3) and R0, the rate at which the
// target's fresh answers disagree with the reference values, over
// R0Answers valid answers (the honest rate of the substitution-rate
// estimate, judge.EstimateMix).
type BaselineKBF struct {
	BatchIDs               []string       `json:"batch_ids"`
	Items                  int            `json:"items"`
	Domains                map[string]int `json:"domains"`
	TargetItems            int            `json:"target_items"`
	Rounds                 int            `json:"rounds"`
	Stopped                string         `json:"stopped"`
	Candidates             int            `json:"candidates"`
	KnownSkipped           int            `json:"known_skipped"`
	RejectedDiscrimination int            `json:"rejected_discrimination"`
	RejectedStability      int            `json:"rejected_stability"`
	RejectedRecheck        int            `json:"rejected_recheck"`
	ItemsPerRequest        int            `json:"items_per_request"`
	KSelf                  int            `json:"k_self"`
	NSelf                  int            `json:"n_self"`
	P0                     float64        `json:"p0"`
	R0                     float64        `json:"r0"`
	R0Answers              int            `json:"r0_answers"`
}

// BaselineFC is the FC reference fingerprint. Counts maps a question id to
// its reference answer counts in the order of the question's categories in
// its batch, with the "other" count last; the derivation answers that chose
// the categories and the column layout are not counted.
type BaselineFC struct {
	BatchIDs          []string         `json:"batch_ids"`
	Questions         int              `json:"questions"`
	Dropped           int              `json:"dropped"`
	Counts            map[string][]int `json:"counts"`
	DerivationSamples int              `json:"derivation_samples"`
	ReferenceSamples  int              `json:"reference_samples"`
	HoldoutSamples    int              `json:"holdout_samples"`
	SubstituteSamples int              `json:"substitute_samples"`
	// EmptyRule is how empty answers were counted: FCEmptyRuleInvalid
	// (dropped as invalid), or "" for the legacy rule of baselines that
	// state none, which counted them as the other category. An audit uses
	// the baseline only when it matches the audit method's rule (dr §5.3).
	EmptyRule string `json:"empty_rule,omitempty"`
}

// FCEmptyRuleInvalid is the FC empty-answer rule under which an empty
// answer is invalid rather than the other category (AuditFCRule.EmptyAnswer,
// BaselineFC.EmptyRule).
const FCEmptyRuleInvalid = "invalid"

// BaselineL3 is the protocol behaviour of the reference (spec §8.1 step 5).
type BaselineL3 struct {
	Normal    L3Observation `json:"normal"`
	Error     L3Observation `json:"error"`
	Cache     L3Cache       `json:"cache"`
	Reasoning L3TokenStats  `json:"reasoning"`
}

// L3Observation is the shape of one answer: its status, envelope class
// (probe.EnvelopeClass), finish reason, error type and code, the usage
// fields it reported and the names of its kept response headers.
type L3Observation struct {
	Status       int      `json:"status"`
	Envelope     string   `json:"envelope"`
	FinishReason string   `json:"finish_reason,omitempty"`
	ErrorType    string   `json:"error_type,omitempty"`
	ErrorCode    string   `json:"error_code,omitempty"`
	Usage        []string `json:"usage"`
	Headers      []string `json:"headers"`
}

// L3Cache are the input and cached tokens of a long prompt sent twice; -1
// means not reported.
type L3Cache struct {
	FirstInput   int `json:"first_input"`
	FirstCached  int `json:"first_cached"`
	SecondInput  int `json:"second_input"`
	SecondCached int `json:"second_cached"`
}

// L3TokenStats are the reasoning and output tokens of the target's audit
// answers (KBF self-check and fresh passes, FC reference and holdout).
type L3TokenStats struct {
	Samples           int     `json:"samples"`
	ReasoningReported int     `json:"reasoning_reported"`
	ReasoningNonzero  int     `json:"reasoning_nonzero"`
	ReasoningMedian   float64 `json:"reasoning_median"`
	ReasoningP95      float64 `json:"reasoning_p95"`
	OutputMedian      float64 `json:"output_median"`
}

// BaselineL0 is the reference's own signature replay (spec §8.1 step 6).
// Verdict is a probe.L0Verdict, or not_run_phase1 for a source phase 1 does
// not check.
type BaselineL0 struct {
	Ran                bool     `json:"ran"`
	Verdict            string   `json:"verdict"`
	Reason             string   `json:"reason"`
	Effort             string   `json:"effort,omitempty"`
	Attempts           int      `json:"attempts"`
	TokensWithBlock    int      `json:"tokens_with_block"`
	TokensWithoutBlock int      `json:"tokens_without_block"`
	Transformations    []string `json:"transformations,omitempty"`
}

// BaselineDiscriminator is one discriminator of the registration: whether it
// answered with its own profile after rejecting the target's parameters,
// its L1 vector and G1, the rate at which its substitution-pass answers
// disagree with the target's reference values, over G1Answers valid
// answers (the substitute rate of judge.EstimateMix).
type BaselineDiscriminator struct {
	ReferenceID int64       `json:"reference_id"`
	ModelKey    string      `json:"model_key"`
	Vendor      string      `json:"vendor"`
	SourceType  string      `json:"source_type"`
	OwnProfile  bool        `json:"own_profile"`
	L1          *BaselineL1 `json:"l1,omitempty"`
	G1          float64     `json:"g1"`
	G1Answers   int         `json:"g1_answers"`
}

// registrationState is the sealed working state of a run.
type registrationState struct {
	// Done lists the committed steps.
	Done []string `json:"done"`
	// Answered and Fallback keep, per source key, the request kinds the
	// source answered and whether it fell back to its own profile, so a
	// resumed run applies the same rejection policy.
	Answered map[string][]string    `json:"answered"`
	Fallback map[string]bool        `json:"fallback"`
	L1       map[string]*BaselineL1 `json:"l1"`
	KBF      kbfState               `json:"kbf"`
	FC       fcState                `json:"fc"`
	L3       *BaselineL3            `json:"l3,omitempty"`
	L0       *BaselineL0            `json:"l0,omitempty"`
	// Framing is the measured chat framing, stored by stepFinalize.
	Framing  *framingResult `json:"framing,omitempty"`
	BatchIDs []string       `json:"batch_ids,omitempty"`
	// Activatable is set by the calibration when an honest simulated audit
	// passed, with both the KBF and the FC layer valid, and the calibration
	// passed its acceptance gate; Refusal is the gate's failed criteria.
	Activatable bool   `json:"activatable,omitempty"`
	Refusal     string `json:"refusal,omitempty"`
	// Lineup is the working state of a LINEUP pool generation.
	Lineup *lineupPoolState `json:"lineup,omitempty"`
	// Filler is the working state of a filler corpus generation.
	Filler *fillerPoolState `json:"filler,omitempty"`
}

// registrationRun is one running registration.
type registrationRun struct {
	// ctx is the run's context: the system task's, cancelled when the task
	// is cancelled or loses its lease.
	ctx      context.Context
	deps     Deps
	run      *model.FpRun
	def      MethodDefinition
	domains  map[string]probe.KBFDomain
	plan     RegistrationPlan
	progress RegistrationProgress
	state    registrationState
	target   *referenceSource
	discs    []*referenceSource
	budget   *registrationBudget

	report       func(done, total int)
	reportMu     sync.Mutex
	doneRequests int
	activated    bool
	// knownKBF caches knownKBFKeys.
	knownKBF map[string]bool
}

// ReferenceProtocol is the protocol a reference's probes are sent with: its
// stored protocol, or the natural one of its source (chat completions for
// OpenAI and for Google through OpenRouter, the messages API for Anthropic,
// generateContent for Google).
func ReferenceProtocol(ref *model.FpReference) (Protocol, error) {
	if ref == nil {
		return "", errors.New("fingerprint: nil reference")
	}
	p := Protocol(ref.Protocol)
	if p == "" {
		switch {
		case ref.Vendor == VendorAnthropic:
			p = ProtocolAnthropic
		case ref.Vendor == VendorGoogle && ref.SourceType == SourceTypeOfficial:
			p = ProtocolGemini
		default:
			p = ProtocolOpenAIChat
		}
	}
	if !ProtocolAvailable(ref.SourceType, ref.Vendor, p) {
		return "", common.NewMessage("Protocol {{protocol}} is not available for this source",
			map[string]any{"protocol": string(p)})
	}
	return p, nil
}

// NewRegistrationRun returns the pending run of a confirmed plan, first
// activating the method version from the current settings when none is
// active; it refuses when the active version is not the plan's. The caller
// inserts the run with model.CreateFpRun and starts the
// fingerprint_register system task with its id; RunRegistration then
// executes exactly this plan.
func NewRegistrationRun(ref *model.FpReference, plan RegistrationPlan) (*model.FpRun, error) {
	if ref == nil || ref.Id != plan.ReferenceID || plan.Hash == "" || plan.MethodVersion == "" {
		return nil, errors.New("fingerprint: the plan does not belong to this reference")
	}
	active, err := EnsureActiveMethod(CurrentDeps().Now().Unix())
	if err != nil {
		return nil, err
	}
	if active.Version != plan.MethodVersion {
		return nil, common.NewMessage("The estimate has changed, please review it again")
	}
	progress := RegistrationProgress{
		PlanHash:         plan.Hash,
		DiscriminatorIDs: slices.Clone(plan.DiscriminatorIDs),
		Options:          plan.Options,
		Settings:         plan.Settings,
		Completed:        []string{},
		Steps:            []RegistrationStep{},
	}
	text, err := common.Marshal(progress)
	if err != nil {
		return nil, err
	}
	return &model.FpRun{
		Kind:          model.FpRunKindBaseline,
		ModelKey:      ref.ModelKey,
		ReferenceId:   ref.Id,
		MethodVersion: plan.MethodVersion,
		Status:        model.FpRunStatusPending,
		Progress:      string(text),
		CreatedAt:     CurrentDeps().Now().Unix(),
		LogIndex:      model.FpLogIndexNone,
	}, nil
}

// RunRegistration executes the registration run runID (kind baseline): it
// loads the confirmed plan, checks that the reference, its discriminators
// and the method are unchanged, and runs the steps that are not committed
// yet, reporting progress in requests against the plan's estimate (progress
// may be nil; it is called from the worker goroutines, never two calls at
// once, and with done == total only at the end). On success the baseline
// is active (older baselines of the model and source type superseded) when
// the plan activates, and partial otherwise; its batches are stored as
// drafts and its calibration report is attached. On
// failure the run is failed (cancelled when ctx was cancelled) with the
// error, and the data committed so far is kept; running it again resumes.
// A panic in a step fails the run the same way, with the money spent so
// far recorded. A run that already succeeded is left alone.
//
// The fingerprint_register task runs every spending registration-type run
// through here, so a run of kind lineup_pool goes to RunLineupPool and one
// of kind filler_pool to RunFillerPool.
func RunRegistration(ctx context.Context, runID int64, progress func(done, total int)) (err error) {
	run, err := model.GetFpRun(runID)
	if err != nil {
		return err
	}
	switch run.Kind {
	case model.FpRunKindLineupPool:
		return RunLineupPool(ctx, runID, progress)
	case model.FpRunKindFillerPool:
		return RunFillerPool(ctx, runID, progress)
	}
	if run.Kind != model.FpRunKindBaseline {
		return common.NewMessage("Fingerprint run {{id}} is not a baseline registration", map[string]any{"id": runID})
	}
	if run.Status == model.FpRunStatusSucceeded {
		return nil
	}
	r := &registrationRun{ctx: ctx, deps: CurrentDeps(), run: run, report: progress}
	defer func() {
		if p := recover(); p != nil {
			// Only the panic value's type is logged, with the stack: the
			// value can carry probe or answer text.
			common.SysError(common.LogText("fingerprint registration run %d panicked: %T\n%s", runID, p, string(debug.Stack())))
			err = r.fail(common.NewMessage("The registration stopped because of an internal error"))
		}
	}()
	if err := r.prepare(); err != nil {
		return r.fail(err)
	}
	// FC runs before KBF: the KBF generation rounds go on while the budget
	// covers another round and the steps after the rounds, and what ran
	// before them counts at its actual cost rather than at the plan's
	// estimate, which assumes long answers and can be far above it.
	steps := []func() error{
		r.stepL1, r.stepFC, r.stepKBF, r.stepL3, r.stepL0, r.stepFraming, r.stepFinalize, r.stepCalibration, r.activate,
	}
	for _, step := range steps {
		if err := step(); err != nil {
			return r.fail(err)
		}
	}
	return nil
}

// prepare loads the run's plan and state, checks that nothing it depends on
// changed since the plan was confirmed, builds the executors, makes sure the
// baseline row exists and marks the run running.
func (r *registrationRun) prepare() error {
	// The working state and the bank are sealed with the data key.
	if _, err := DataKey(); err != nil {
		return err
	}
	if err := common.UnmarshalJsonStr(r.run.Progress, &r.progress); err != nil {
		return fmt.Errorf("fingerprint: decode the progress of run %d: %w", r.run.Id, err)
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
	if r.state.L1 == nil {
		r.state.L1 = map[string]*BaselineL1{}
	}
	// cost_estimate holds at least what earlier attempts may have spent (the
	// ceiling written ahead of their requests), so the cap holds across a
	// crash.
	runID := r.run.Id
	r.budget = &registrationBudget{
		maxUSD: r.progress.Options.MaxUSD, spentUSD: r.run.CostEstimate, ceiling: r.run.CostEstimate, tokens: r.run.TokensUsed,
		persist: func(usd float64) error { return model.RaiseFpRunCostEstimate(runID, usd) },
	}
	r.doneRequests = r.progress.Requests

	ref, discs, err := r.confirmPlan()
	if err != nil {
		return err
	}
	if r.target, err = r.newSource(ref, sourceTarget); err != nil {
		return err
	}
	for _, disc := range discs {
		src, err := r.newSource(disc, "disc_"+strconv.FormatInt(disc.Id, 10))
		if err != nil {
			return err
		}
		r.discs = append(r.discs, src)
	}
	if err := r.ensureBaseline(); err != nil {
		return err
	}
	return r.markRunning()
}

// markRunning marks the run running for this attempt, keeping the start of
// its first one, and clears the error of the last one. In one transaction
// under the run's row lock it reopens the settlement of a run that ended
// and was settled before (dr §16.5): its progress records the charge
// booked so far (Settled) and settled_at goes back to 0, so the settlement
// after this attempt books the spend beyond it. A settlement waiting for
// the lock then finds the run running and books nothing.
func (r *registrationRun) markRunning() error {
	fields := map[string]any{
		"status": model.FpRunStatusRunning, "started_at": cmp.Or(r.run.StartedAt, r.now()), "finished_at": int64(0), "error": "",
	}
	err := model.DB.Transaction(func(tx *gorm.DB) error {
		locked, err := model.LockFpRunBudget(tx, r.run.Id)
		if err != nil {
			return err
		}
		if locked.SettledAt > 0 {
			counts, err := model.CountFpRunRequestCharges(tx, r.run.Id)
			if err != nil {
				return err
			}
			settled := registrationCharge(locked, counts)
			r.progress.Settled = &settled
			fields["settled_at"] = int64(0)
		}
		r.progress.ErrorMessage = nil
		text, err := common.Marshal(r.progress)
		if err != nil {
			return err
		}
		fields["progress"] = string(text)
		return model.UpdateFpRunTx(tx, r.run.Id, fields)
	})
	if err != nil {
		return err
	}
	r.run.Status = model.FpRunStatusRunning
	return nil
}

// confirmPlan recomputes the plan from the stored options and settings and
// refuses to run when its hash differs from the confirmed one: the
// reference, a discriminator or the active method changed in between.
func (r *registrationRun) confirmPlan() (*model.FpReference, []*model.FpReference, error) {
	changed := common.NewMessage("The estimate has changed, please review it again")
	ref, err := model.GetFpReference(r.run.ReferenceId)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil, changed
	}
	if err != nil {
		return nil, nil, err
	}
	rows, err := model.GetFpReferencesByIDs(r.progress.DiscriminatorIDs)
	if err != nil {
		return nil, nil, err
	}
	discs := make([]*model.FpReference, len(rows))
	for i := range rows {
		discs[i] = &rows[i]
	}
	active, err := model.GetActiveFpMethodVersion()
	if err != nil {
		return nil, nil, err
	}
	if active == nil || active.Version != r.run.MethodVersion {
		return nil, nil, changed
	}
	def, err := LoadMethodDefinition(active)
	if err != nil {
		return nil, nil, err
	}
	plan, err := planRegistration(ref, discs, r.progress.Options, r.progress.Settings, active, def)
	if err != nil {
		return nil, nil, err
	}
	if plan.Hash != r.progress.PlanHash {
		return nil, nil, changed
	}
	r.plan, r.def = plan, def
	r.domains = make(map[string]probe.KBFDomain, len(def.Suite.KBF.Domains))
	for _, d := range def.Suite.KBF.Domains {
		r.domains[d.ID] = d
	}
	return ref, discs, nil
}

// newSource builds the source of ref. A discriminator of the target's vendor
// answers probes with the target's parameters (SubstituteProfile).
func (r *registrationRun) newSource(ref *model.FpReference, key string) (*referenceSource, error) {
	exec, err := r.deps.NewExecutor(ref)
	if err != nil {
		return nil, err
	}
	protocol, err := ReferenceProtocol(ref)
	if err != nil {
		return nil, err
	}
	own, err := ReferenceProfileOf(ref)
	if err != nil {
		return nil, err
	}
	src := &referenceSource{key: key, ref: ref, exec: exec, protocol: protocol, own: own, answer: own,
		answered: map[string]bool{}, rejections: map[string]int{}}
	if r.target != nil {
		src.answer = SubstituteProfile(r.target.own, r.target.ref.Vendor, own, ref.Vendor)
		src.substitutes = ref.Vendor == r.target.ref.Vendor
	}
	src.fallback = r.state.Fallback[key]
	for _, kind := range r.state.Answered[key] {
		src.answered[kind] = true
	}
	return src, nil
}

// ensureBaseline creates the run's baseline row (status building) together
// with the run's reference to it, or reopens the one of an earlier attempt.
func (r *registrationRun) ensureBaseline() error {
	if r.run.BaselineId != 0 {
		baseline, err := model.GetFpBaseline(r.run.BaselineId)
		if err != nil {
			return err
		}
		if baseline.Status == model.FpBaselineStatusFailed {
			return model.UpdateFpBaseline(baseline.Id, map[string]any{"status": model.FpBaselineStatusBuilding})
		}
		return nil
	}
	baseline := &model.FpBaseline{
		ReferenceId:       r.target.ref.Id,
		ModelKey:          r.target.ref.ModelKey,
		SourceType:        r.target.ref.SourceType,
		MethodVersion:     r.run.MethodVersion,
		Status:            model.FpBaselineStatusBuilding,
		RegistrationRunId: r.run.Id,
		CreatedAt:         r.now(),
		LogIndex:          model.FpLogIndexNone,
	}
	err := model.DB.Transaction(func(tx *gorm.DB) error {
		if err := model.CreateFpBaseline(tx, baseline); err != nil {
			return err
		}
		return model.UpdateFpRunTx(tx, r.run.Id, map[string]any{"baseline_id": baseline.Id})
	})
	if err == nil {
		r.run.BaselineId = baseline.Id
	}
	return err
}

func (r *registrationRun) now() int64 { return r.deps.Now().Unix() }

func (r *registrationRun) layer(name string) bool {
	return slices.Contains(r.progress.Options.Layers, name)
}

func (r *registrationRun) done(step string) bool {
	return slices.Contains(r.state.Done, step)
}

// rand is the deterministic random stream of this run named by labels.
func (r *registrationRun) rand(labels ...string) *rand.Rand {
	return r.deps.NewRand(append([]string{"registration", strconv.FormatInt(r.run.Id, 10)}, labels...)...)
}

// sources lists the target followed by the discriminators.
func (r *registrationRun) sources() []*referenceSource {
	return append([]*referenceSource{r.target}, r.discs...)
}

// advance reports n more finished requests. Progress is counted in
// requests against the plan's estimate and stays below 100% until the run
// is done.
func (r *registrationRun) advance(n int) {
	r.reportMu.Lock()
	defer r.reportMu.Unlock()
	r.doneRequests += n
	if r.report != nil {
		total := max(r.plan.Requests, 1)
		r.report(min(r.doneRequests, total-1), total)
	}
}

// begin records that step started; a failed progress write only delays the
// display, the step's commit writes the progress again.
func (r *registrationRun) begin(step string) {
	r.progress.Current = step
	if text, err := common.Marshal(r.progress); err == nil {
		_ = model.UpdateFpRun(r.run.Id, map[string]any{"progress": string(text)})
	}
}

// stepCommit is what a step stores when it completes.
type stepCommit struct {
	rows     []model.FpProbeResult
	batches  []*model.FpProbeBatch
	evals    []model.FpEvalResult
	baseline map[string]any
	run      map[string]any
	// framing is the reference's measured token framing (stepFinalize).
	framing *model.FpTokenFraming
	// also writes further rows of the step in its transaction (the filler
	// corpus and its items).
	also func(tx *gorm.DB) error
}

// commitStep records the completed step with its results, the sealed state,
// the progress and the spending in one transaction. The sealed state's list
// of done steps is what a resumed run trusts; the public progress is only
// replaced once the transaction succeeded, so a failed commit never shows
// the step as completed.
func (r *registrationRun) commitStep(step string, c stepCommit) error {
	record := r.budget.closeStep(step, r.now())
	r.state.Done = append(r.state.Done, step)
	for _, src := range r.sources() {
		r.state.Answered[src.key] = src.answeredKinds()
		src.mu.Lock()
		r.state.Fallback[src.key] = src.fallback
		src.mu.Unlock()
	}
	progress := r.progress
	progress.Current = ""
	progress.Completed = append(slices.Clone(r.progress.Completed), step)
	progress.Requests += record.Requests
	progress.Steps = append(slices.Clone(r.progress.Steps), record)
	if len(progress.Steps) > maxRecentSteps {
		progress.Steps = progress.Steps[len(progress.Steps)-maxRecentSteps:]
	}
	progressText, err := common.Marshal(progress)
	if err != nil {
		return err
	}
	stateText, err := common.Marshal(r.state)
	if err != nil {
		return err
	}
	sealed, err := Seal(stateText)
	if err != nil {
		return err
	}
	// While the run goes on, cost_estimate keeps the spending ceiling
	// (registrationBudget), never less than what the run may have spent.
	_, tokens := r.budget.totals()
	fields := map[string]any{
		"progress":      string(progressText),
		"layer_results": model.LongText(sealed),
		"cost_estimate": r.budget.recorded(),
		"tokens_used":   tokens,
	}
	maps.Copy(fields, c.run)
	err = model.DB.Transaction(func(tx *gorm.DB) error {
		if err := model.InsertFpProbeResults(tx, c.rows); err != nil {
			return err
		}
		for _, batch := range c.batches {
			if err := model.CreateFpProbeBatch(tx, batch); err != nil {
				return err
			}
		}
		if err := model.InsertFpEvalResults(tx, c.evals); err != nil {
			return err
		}
		if err := model.UpdateFpBaselineTx(tx, r.run.BaselineId, c.baseline); err != nil {
			return err
		}
		if c.framing != nil {
			if err := model.StoreFpTokenFramingTx(tx, c.framing); err != nil {
				return err
			}
		}
		if c.also != nil {
			if err := c.also(tx); err != nil {
				return err
			}
		}
		return model.UpdateFpRunTx(tx, r.run.Id, fields)
	})
	if err != nil {
		return err
	}
	r.progress = progress
	common.SysLog(common.LogText("fingerprint registration run %d: step %s done (%d requests, %.4f USD)",
		r.run.Id, step, record.Requests, record.CostUSD))
	return nil
}

// fail records err on the run and returns the error to report: its English
// text in fp_runs.error, for the server log, and the console message it
// carries, if any, as progress.error_message (key and params, which the
// console translates). A cancelled context cancels the run and an expired
// one fails it, both with a message that says the run can be resumed. The
// baseline of an unfinished run is marked failed so it never counts as a
// registered baseline.
func (r *registrationRun) fail(err error) error {
	status := model.FpRunStatusFailed
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		if errors.Is(err, context.Canceled) {
			status = model.FpRunStatusCancelled
		}
		err = common.NewMessage("The registration was interrupted; run it again to resume")
	}
	text := err.Error()
	if utf8.RuneCountInString(text) > maxRunErrorRunes {
		text = string([]rune(text)[:maxRunErrorRunes])
	}
	fields := map[string]any{"status": status, "error": text, "finished_at": r.now()}
	var message *common.Message
	errors.As(err, &message)
	if r.budget != nil {
		// Every request of the run has settled (runCalls waits for its
		// workers), so the spending replaces the ceiling written ahead.
		usd, tokens := r.budget.totals()
		fields["cost_estimate"] = usd
		fields["tokens_used"] = tokens
	}
	// A run that failed before prepare read its progress keeps the stored
	// one, with this error; one whose progress cannot be read keeps it as
	// it is.
	if r.budget != nil || common.UnmarshalJsonStr(r.run.Progress, &r.progress) == nil {
		r.progress.Current = ""
		r.progress.ErrorMessage = message
		if progressText, marshalErr := common.Marshal(r.progress); marshalErr == nil {
			fields["progress"] = string(progressText)
		}
	}
	if updateErr := model.UpdateFpRun(r.run.Id, fields); updateErr != nil {
		common.SysError(common.LogText("fingerprint registration run %d: cannot record its failure: %v", r.run.Id, updateErr))
	}
	if r.run.BaselineId != 0 && !r.activated {
		// Only a baseline still being built fails: one an earlier attempt
		// already activated stays active.
		if updateErr := model.FailBuildingFpBaseline(r.run.BaselineId); updateErr != nil {
			common.SysError(common.LogText("fingerprint registration run %d: cannot mark baseline %d failed: %v", r.run.Id, r.run.BaselineId, updateErr))
		}
	}
	common.SysError(common.LogText("fingerprint registration run %d %s: %s", r.run.Id, status, text))
	return err
}

// activate makes the baseline active, superseding the older baselines of
// the same model and source type, or partial when it cannot back an audit
// (the plan does not build all of L1, KBF and FC, or no honest simulated
// audit passed), so the active baseline stays; it marks the run succeeded.
func (r *registrationRun) activate() error {
	status := model.FpBaselineStatusActive
	var err error
	var runError *common.Message
	switch {
	case r.plan.Activates && r.state.Refusal != "":
		// The calibration acceptance gate refused it: the run succeeds, its
		// error says why the baseline stays partial, and root is told.
		runError = common.NewMessage(errBaselineNotAccepted, map[string]any{"id": r.run.BaselineId, "criteria": r.state.Refusal})
		common.SysLog(common.LogText("fingerprint registration run %d: baseline %d stays partial: its calibration failed the acceptance (%s)",
			r.run.Id, r.run.BaselineId, r.state.Refusal))
	case r.plan.Activates && !r.state.Activatable:
		common.SysLog(common.LogText("fingerprint registration run %d: baseline %d stays partial: no honest simulated audit passed with both the KBF and the FC layer valid",
			r.run.Id, r.run.BaselineId))
	}
	if r.plan.Activates && r.state.Activatable {
		// Once the transparency log exists, the baseline and its
		// calibration evaluations are logged in the activation transaction,
		// which is retried when a concurrent append wins the race.
		err = retryLogAppend(r.ctx, func() error {
			return model.ActivateFpBaselineTx(r.run.BaselineId, map[string]any{}, logActivatedBaselineTx)
		})
		if err == nil {
			if _, reconcileErr := ReconcileLog(context.Background()); reconcileErr != nil {
				common.SysError(common.LogText("fingerprint baseline %d is active but not logged yet: %s", r.run.BaselineId, reconcileErr.Error()))
			}
		}
	} else {
		status = model.FpBaselineStatusPartial
		err = model.UpdateFpBaseline(r.run.BaselineId, map[string]any{"status": status})
	}
	if err != nil {
		return err
	}
	r.activated = true
	batchIDs, err := common.Marshal(r.state.BatchIDs)
	if err != nil {
		return err
	}
	r.progress.Current = ""
	// The message is set on a copy: when this update fails, fail stores
	// r.progress next to its own error, without the message.
	progress := r.progress
	progress.ErrorMessage = runError
	errorText := ""
	if runError != nil {
		errorText = runError.Error()
	}
	progressText, err := common.Marshal(progress)
	if err != nil {
		return err
	}
	usd, tokens := r.budget.totals()
	err = model.UpdateFpRun(r.run.Id, map[string]any{
		"status":        model.FpRunStatusSucceeded,
		"finished_at":   r.now(),
		"error":         errorText,
		"batch_ids":     model.LongText(batchIDs),
		"progress":      string(progressText),
		"cost_estimate": usd,
		"tokens_used":   tokens,
	})
	if err != nil {
		return err
	}
	r.reportMu.Lock()
	if r.report != nil {
		total := max(r.plan.Requests, r.doneRequests, 1)
		r.report(total, total)
	}
	r.reportMu.Unlock()
	common.SysLog(common.LogText("fingerprint registration run %d succeeded: baseline %d %s, %d batches, %.4f USD",
		r.run.Id, r.run.BaselineId, status, len(r.state.BatchIDs), usd))
	if runError != nil {
		notifyBaselineNotAccepted(r.run.BaselineId, r.state.Refusal)
	}
	return nil
}
