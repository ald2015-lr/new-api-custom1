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
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/probe"
	"github.com/QuantumNous/new-api/setting/operation_setting"
)

// Assumptions of the registration estimate, from the phase-0 pilot (report
// §5 and §6). Every plan step states the ones it uses in its note. The
// estimate is an expectation, not a bound: the budget guard of the run
// (MaxUSD) is the bound.
const (
	// Visible output tokens of one answer of each kind.
	planKBFAnswerTokens       = 8
	planFCAnswerTokens        = 4
	planL1AnswerTokens        = 24
	planGenerationEntryTokens = 20
	planFCPromptTokens        = 30
	// Reasoning tokens of a profile that reasons: before a short answer at
	// the lowest effort, and before a generated list.
	planReasoningTokens           = 160
	planGenerationReasoningTokens = 1024
	// Selection yields of the KBF bank (phase-0 report §6.2: stability
	// 0.80-1.00, discrimination 0.12-0.32 with long-tail generation).
	planCandidateYield      = 0.9
	planDiscriminationPass  = 0.25
	planDiscriminationDecay = 0.8
	planStabilityPass       = 0.85
	// FC generation normally needs two requests for one batch of prompts.
	planFCGenerationRequests = 2
	// The L0 mint: a short prompt with one tool, and a reasoning step.
	planL0InputTokens  = 180
	planL0OutputTokens = 320
)

// Sample texts sized like the probes the estimate cannot render exactly.
const (
	planKBFSubjectSample = "Example subject name (Example Country)"
	planFCPromptSample   = "Name one kind of tree that grows in a city park. Output only its name."
)

// Bounds of the registration options.
const (
	maxRegistrationUSD         = 10000
	maxRegistrationKBFItems    = 5000
	maxRegistrationFCQuestions = 100
)

// PlanRegistration estimates the registration of ref with the discriminator
// references discs (the references that answer as substitutes for KBF
// discrimination and the substitution controls), without calling any
// upstream. Options left zero take their defaults; s nil reads the current
// settings. The plan follows the active method version or, when none is
// active yet, the version NewRegistrationRun will activate from the current
// settings. Its Hash is what the administrator confirms; NewRegistrationRun
// turns the confirmed plan into a run.
func PlanRegistration(ref *model.FpReference, discs []*model.FpReference, opts RegistrationOptions, s *operation_setting.FingerprintSetting) (RegistrationPlan, error) {
	if s == nil {
		s = operation_setting.GetFingerprintSetting()
	}
	// The bank and the working state are sealed with the data key.
	if _, err := DataKey(); err != nil {
		return RegistrationPlan{}, err
	}
	// Planning activates nothing (an activation appends to the transparency
	// log): with no active version, the plan names the version that
	// NewRegistrationRun will activate from the current settings.
	version, err := model.GetActiveFpMethodVersion()
	if err != nil {
		return RegistrationPlan{}, err
	}
	if version == nil {
		versions, err := model.ListFpMethodVersions()
		if err != nil {
			return RegistrationPlan{}, err
		}
		if version, _, err = nextMethodVersion(CurrentMethodDefinition(nil), versions, CurrentDeps().Now().Unix()); err != nil {
			return RegistrationPlan{}, err
		}
	}
	def, err := LoadMethodDefinition(version)
	if err != nil {
		return RegistrationPlan{}, err
	}
	if opts.MaxUSD == 0 {
		opts.MaxUSD = s.RegistrationMaxUSD
	}
	settings := RegistrationSettings{
		KBFGenerationPerRequest:  s.KBFGenerationPerRequest,
		KBFMaxGenerationRounds:   s.KBFMaxGenerationRounds,
		Concurrency:              s.RegistrationConcurrency,
		RequestTimeoutSeconds:    s.RequestTimeoutSeconds,
		GenerationTimeoutSeconds: s.GenerationTimeoutSeconds,
	}
	return planRegistration(ref, discs, opts, settings, version, def)
}

// planRegistration is PlanRegistration with the method and the settings
// given; a run recomputes its plan with it to check the confirmed hash.
func planRegistration(ref *model.FpReference, discs []*model.FpReference, opts RegistrationOptions, settings RegistrationSettings, version *model.FpMethodVersion, def MethodDefinition) (RegistrationPlan, error) {
	opts, err := resolveRegistrationOptions(opts, def, ref)
	if err != nil {
		return RegistrationPlan{}, err
	}
	if settings.KBFGenerationPerRequest < 1 || settings.KBFMaxGenerationRounds < 1 ||
		settings.Concurrency < 1 || settings.RequestTimeoutSeconds < 1 || settings.GenerationTimeoutSeconds < 1 {
		return RegistrationPlan{}, errors.New("fingerprint: registration settings must be positive")
	}
	if err := checkRegistrationReferences(ref, discs, opts); err != nil {
		return RegistrationPlan{}, err
	}
	discs = slices.Clone(discs)
	slices.SortFunc(discs, func(a, b *model.FpReference) int { return cmp.Compare(a.Id, b.Id) })

	e, err := newRegistrationEstimator(ref, discs, opts, settings, def)
	if err != nil {
		return RegistrationPlan{}, err
	}
	plan := RegistrationPlan{
		ReferenceID:      ref.Id,
		ModelKey:         ref.ModelKey,
		MethodVersion:    version.Version,
		DiscriminatorIDs: make([]int64, len(discs)),
		Options:          opts,
		Settings:         settings,
		Activates:        slices.Contains(opts.Layers, LayerL1) && slices.Contains(opts.Layers, LayerKBF) && slices.Contains(opts.Layers, LayerFC),
		Steps:            e.estimate(),
		MaxUSD:           opts.MaxUSD,
		kbfRoundUSD:      e.kbfRoundUSD,
		postRoundUSD:     e.postRoundUSD,

		FCQuestionsPerBatch: def.Suite.FC.QuestionsPerBatch,
	}
	if slices.Contains(opts.Layers, LayerFC) {
		// The batches registration_finalize.go cuts from the usable
		// questions, here all of them.
		plan.FCBatchesMax = len(PartitionBatchItems(make([]struct{}, opts.FCQuestions), max(def.Suite.FC.QuestionsPerBatch, 1),
			def.Thresholds.FCMinQuestions))
	}
	for i, d := range discs {
		plan.DiscriminatorIDs[i] = d.Id
	}
	for _, step := range plan.Steps {
		plan.Requests += step.Requests
		plan.InputTokens += step.InputTokens
		plan.OutputTokens += step.OutputTokens
		plan.CostUSD += step.CostUSD
	}
	plan.Hash, err = registrationPlanHash(ref, discs, opts, settings, version)
	return plan, err
}

// resolveRegistrationOptions fills in the defaults of opts for reference
// ref and checks them against the method. No layers means every layer,
// framing only when ref is an OpenAI reference on the chat protocol.
func resolveRegistrationOptions(opts RegistrationOptions, def MethodDefinition, ref *model.FpReference) (RegistrationOptions, error) {
	if err := def.checkBatchSizes(); err != nil {
		return RegistrationOptions{}, err
	}
	out := RegistrationOptions{
		Layers:         []string{},
		KBFDomains:     []string{},
		KBFTargetItems: cmp.Or(opts.KBFTargetItems, def.Suite.KBF.TargetItems),
		FCQuestions:    cmp.Or(opts.FCQuestions, def.Suite.FC.QuestionsPerBatch),
		MaxUSD:         opts.MaxUSD,
	}
	for _, layer := range opts.Layers {
		if !slices.Contains(registrationLayers, layer) {
			return out, common.NewMessage("Registration layer {{layer}} is unknown", map[string]any{"layer": layer})
		}
	}
	// The framing measures chat traffic, so it is on by default only for an
	// OpenAI reference registered on the chat protocol: a model registered
	// on Responses may answer chat requests with 404, which would fail the
	// run at its last measuring step on every resume. Choosing the layer
	// still adds it.
	framingByDefault := false
	if ref != nil && ref.Vendor == VendorOpenAI {
		p, err := ReferenceProtocol(ref)
		framingByDefault = err == nil && p == ProtocolOpenAIChat
	}
	for _, layer := range registrationLayers {
		byDefault := len(opts.Layers) == 0 && (layer != LayerFraming || framingByDefault)
		if byDefault || slices.Contains(opts.Layers, layer) {
			out.Layers = append(out.Layers, layer)
		}
	}
	for _, id := range opts.KBFDomains {
		if !slices.ContainsFunc(def.Suite.KBF.Domains, func(d probe.KBFDomain) bool { return d.ID == id }) {
			return out, common.NewMessage("KBF domain {{domain}} is unknown", map[string]any{"domain": id})
		}
	}
	for _, d := range def.Suite.KBF.Domains {
		if (len(opts.KBFDomains) == 0 && d.DefaultEnabled) || slices.Contains(opts.KBFDomains, d.ID) {
			out.KBFDomains = append(out.KBFDomains, d.ID)
		}
	}
	type bound struct {
		name     string
		ok       bool
		min, max any
	}
	minItems := max((def.Suite.KBF.BatchSize+1)/2, def.Thresholds.KBFMinValid)
	bounds := []bound{
		// NaN fails the comparison.
		{"max_usd", out.MaxUSD > 0 && out.MaxUSD <= maxRegistrationUSD, 0, maxRegistrationUSD},
	}
	if slices.Contains(out.Layers, LayerKBF) {
		bounds = append(bounds,
			bound{"kbf_target_items", out.KBFTargetItems >= minItems && out.KBFTargetItems <= maxRegistrationKBFItems, minItems, maxRegistrationKBFItems},
			bound{"kbf_domains", len(out.KBFDomains) > 0, 1, len(def.Suite.KBF.Domains)})
	}
	if slices.Contains(out.Layers, LayerFC) {
		minQuestions := def.Thresholds.FCMinQuestions
		bounds = append(bounds, bound{"fc_questions",
			out.FCQuestions >= minQuestions && out.FCQuestions <= maxRegistrationFCQuestions, minQuestions, maxRegistrationFCQuestions})
	}
	for _, b := range bounds {
		if !b.ok {
			return out, common.NewMessage("Registration option {{name}} must be between {{min}} and {{max}}",
				map[string]any{"name": b.name, "min": b.min, "max": b.max})
		}
	}
	return out, nil
}

// checkRegistrationReferences checks that ref can be registered with the
// discriminators discs.
func checkRegistrationReferences(ref *model.FpReference, discs []*model.FpReference, opts RegistrationOptions) error {
	if ref == nil {
		return errors.New("fingerprint: nil reference")
	}
	if ref.Role == model.FpReferenceRoleDiscriminator {
		return common.NewMessage("Discriminator reference {{id}} cannot be registered as a model", map[string]any{"id": ref.Id})
	}
	if err := checkRegistrationSource(ref); err != nil {
		return err
	}
	seen := map[int64]bool{ref.Id: true}
	for _, d := range discs {
		if d == nil {
			return errors.New("fingerprint: nil discriminator reference")
		}
		if seen[d.Id] {
			return common.NewMessage("Reference {{id}} appears more than once in the registration", map[string]any{"id": d.Id})
		}
		seen[d.Id] = true
		if err := checkRegistrationSource(d); err != nil {
			return err
		}
	}
	if slices.Contains(opts.Layers, LayerFraming) {
		if _, err := checkFramingSource(ref); err != nil {
			return err
		}
	}
	if slices.Contains(opts.Layers, LayerKBF) && len(discs) == 0 {
		// Phase-0 report §6.4: discrimination filtering must be on.
		return common.NewMessage("KBF registration needs at least one discriminator reference")
	}
	return nil
}

// checkRegistrationSource checks that a reference can answer a registration:
// enabled, priced (the estimate and the budget guard need prices), with a
// valid protocol and profile.
func checkRegistrationSource(ref *model.FpReference) error {
	if !ref.Enabled {
		return common.NewMessage("Reference {{id}} is disabled", map[string]any{"id": ref.Id})
	}
	if !(ref.PriceInputPerM > 0) || !(ref.PriceOutputPerM > 0) {
		return common.NewMessage("Reference {{id}} needs input and output token prices to estimate and cap the cost",
			map[string]any{"id": ref.Id})
	}
	if _, err := ReferenceProtocol(ref); err != nil {
		return err
	}
	_, err := ReferenceProfileOf(ref)
	return err
}

// registrationEstimator computes the plan steps.
type registrationEstimator struct {
	def      MethodDefinition
	opts     RegistrationOptions
	settings RegistrationSettings
	target   *model.FpReference
	profile  ReferenceProfile
	discs    []*model.FpReference
	// discOwn and discAnswer are each discriminator's own profile and the
	// profile it answers probes with.
	discOwn    []ReferenceProfile
	discAnswer []ReferenceProfile
	domains    []probe.KBFDomain

	kbfRoundUSD  float64
	postRoundUSD float64
}

func newRegistrationEstimator(ref *model.FpReference, discs []*model.FpReference, opts RegistrationOptions, settings RegistrationSettings, def MethodDefinition) (*registrationEstimator, error) {
	profile, err := ReferenceProfileOf(ref)
	if err != nil {
		return nil, err
	}
	e := &registrationEstimator{def: def, opts: opts, settings: settings, target: ref, profile: profile, discs: discs}
	for _, d := range discs {
		own, err := ReferenceProfileOf(d)
		if err != nil {
			return nil, err
		}
		e.discOwn = append(e.discOwn, own)
		e.discAnswer = append(e.discAnswer, SubstituteProfile(profile, ref.Vendor, own, d.Vendor))
	}
	for _, d := range def.Suite.KBF.Domains {
		if slices.Contains(opts.KBFDomains, d.ID) {
			e.domains = append(e.domains, d)
		}
	}
	return e, nil
}

// estimate returns the steps of the selected layers, in run order.
func (e *registrationEstimator) estimate() []PlanStep {
	var steps []PlanStep
	if e.layer(LayerL1) {
		steps = append(steps, e.l1())
	}
	if e.layer(LayerFC) {
		steps = append(steps, e.fc()...)
	}
	if e.layer(LayerKBF) {
		steps = append(steps, e.kbf()...)
	}
	if e.layer(LayerL3) {
		steps = append(steps, e.l3())
	}
	if e.layer(LayerL0) {
		steps = append(steps, e.l0())
	}
	if e.layer(LayerFraming) {
		steps = append(steps, framingPlanStep(e.target, e.profile))
	}
	if e.layer(LayerKBF) || e.layer(LayerFC) {
		cal := e.def.Suite.Calibration
		mixed := cal.SubstitutionRuns * len(cal.MixRates) * len(e.discs)
		steps = append(steps, PlanStep{Name: "calibration", Note: fmt.Sprintf(
			"Offline: %d honest, %d substitution and %d mixed simulated audits resampled from the stored answers; no upstream request.",
			cal.HonestRuns, cal.SubstitutionRuns*len(e.discs), mixed)})
	}
	// What a run still has to pay for once the KBF generation rounds are
	// over: the steps after the last of them. The steps before them have
	// run by then, and the run counts what they actually cost.
	if last := slices.IndexFunc(steps, func(s PlanStep) bool { return s.Name == "kbf_stability" }); last >= 0 {
		for _, step := range steps[last+1:] {
			e.postRoundUSD += step.CostUSD
		}
	}
	return steps
}

func (e *registrationEstimator) layer(name string) bool {
	return slices.Contains(e.opts.Layers, name)
}

// l1 is the L1 vector of the target and of every discriminator.
func (e *registrationEstimator) l1() PlanStep {
	step := PlanStep{Name: "l1"}
	l1 := e.def.Suite.L1
	refs := append([]*model.FpReference{e.target}, e.discs...)
	profiles := append([]ReferenceProfile{e.profile}, e.discOwn...)
	for i, ref := range refs {
		for _, s := range l1.Strings {
			input := estimateTokens(s.Text)
			if hasCountEndpoint(ref) {
				step.Requests += l1.RegistrationRepeats
				step.InputTokens += int64(l1.RegistrationRepeats) * input
				continue
			}
			addPlanRequests(&step, ref, l1.RegistrationRepeats, input, expectedOutput(profiles[i], planL1AnswerTokens, limitFC))
		}
		if hasCountEndpoint(ref) {
			step.Requests++ // the probe that finds the counting endpoint
		}
	}
	step.Note = fmt.Sprintf("%d strings x %d counts for each of %d references. Official OpenAI sources use the free input-token counting endpoint; other sources answer one short request per count (audit parameters, output limit %d) and report their input tokens. Answers without usage are retried up to 3 times (not included).",
		len(l1.Strings), l1.RegistrationRepeats, len(refs), e.profile.Limits.FC)
	return step
}

// kbf estimates bank generation and selection (in rounds), then the
// self-check, fresh and substitution passes over the batched items.
func (e *registrationEstimator) kbf() []PlanStep {
	kbf := e.def.Suite.KBF
	perRequest := e.settings.KBFGenerationPerRequest
	ipr := max(kbf.ItemsPerRequest, 1)
	candidates := float64(len(e.domains)*perRequest) * planCandidateYield
	discPass := planDiscriminationPass * math.Pow(planDiscriminationDecay, float64(max(len(e.discs)-1, 0)))
	survivors := candidates * discPass
	accepted := survivors * planStabilityPass
	rounds := min(max(int(math.Ceil(float64(e.opts.KBFTargetItems)/accepted)), 1), e.settings.KBFMaxGenerationRounds)
	items := min(e.opts.KBFTargetItems, int(float64(rounds)*accepted))
	batched := batchedItemCount(items, kbf.BatchSize, e.def.Thresholds.KBFMinValid)

	var genInput int64
	var questions []string
	for _, d := range e.domains {
		genInput += estimateTokens(probe.KBFGenerationPrompt(d, perRequest, probe.KBFDiversityHints[0]))
		questions = append(questions, probe.KBFQuestionText(d, planKBFSubjectSample))
	}
	genInput /= int64(max(len(e.domains), 1))
	answerInput := estimateTokens(probe.RenderKBFQuestion(e.domains[0], planKBFSubjectSample))
	if ipr > 1 {
		answerInput = estimateTokens(probe.RenderKBFMulti(slices.Repeat(questions[:1], ipr)))
	}
	genOutput := int64(perRequest * planGenerationEntryTokens)
	if profileReasons(e.profile) {
		genOutput += planGenerationReasoningTokens
	}
	genOutput = min(genOutput, int64(e.profile.Limits.Generation))
	answerOutput := expectedOutput(e.profile, planKBFAnswerTokens*ipr, limitKBF)
	perPass := ceilDiv(batched, ipr)

	generation := PlanStep{Name: "kbf_generation", Note: fmt.Sprintf(
		"%d domains x %d entries per request, expected %d of at most %d rounds: %.0f%% of the entries parse as new candidates, %.0f%% of the candidates get a different valid answer from every discriminator and %.0f%% of those are stable (phase-0 pilot), about %.0f accepted items per round. A lower yield runs more rounds, up to %d requests.",
		len(e.domains), perRequest, rounds, e.settings.KBFMaxGenerationRounds, 100*planCandidateYield, 100*discPass,
		100*planStabilityPass, accepted, e.settings.KBFMaxGenerationRounds*len(e.domains))}
	addPlanRequests(&generation, e.target, rounds*len(e.domains), genInput, genOutput)

	discrimination := PlanStep{Name: "kbf_discrimination", Note: fmt.Sprintf(
		"Every discriminator answers each of about %.0f candidates per round %d times with the target's audit parameters (its own vendor's parameters when they differ), %d question(s) per request.",
		candidates, kbf.DiscriminatorPasses, ipr)}
	for i, d := range e.discs {
		addPlanRequests(&discrimination, d, rounds*ceilDiv(int(candidates), ipr)*kbf.DiscriminatorPasses, answerInput,
			expectedOutput(e.discAnswer[i], planKBFAnswerTokens*ipr, limitKBF))
	}

	stability := PlanStep{Name: "kbf_stability", Note: fmt.Sprintf(
		"The target answers about %.0f candidates per round %d times with its audit parameters and %d time(s) with its variant parameters.",
		survivors, kbf.StabilityPasses, kbf.VariantPasses)}
	addPlanRequests(&stability, e.target, rounds*ceilDiv(int(survivors), ipr)*(kbf.StabilityPasses+kbf.VariantPasses), answerInput, answerOutput)
	e.kbfRoundUSD = (generation.CostUSD + discrimination.CostUSD + stability.CostUSD) / float64(rounds)

	self := PlanStep{Name: "kbf_self_check", Note: fmt.Sprintf(
		"One audit pass over the %d batched items (%d accepted, batches of %d, a last batch below half size or below the KBF minimum of valid answers dropped) gives k_self/n_self and p0.",
		batched, items, kbf.BatchSize)}
	addPlanRequests(&self, e.target, perPass, answerInput, answerOutput)
	fresh := PlanStep{Name: "kbf_fresh", Note: fmt.Sprintf(
		"%d audit passes over the batched items: the honest pool of the calibration.", kbf.FreshPasses)}
	addPlanRequests(&fresh, e.target, kbf.FreshPasses*perPass, answerInput, answerOutput)
	calPasses := e.def.Suite.Calibration.DiscriminatorPasses
	substitution := PlanStep{Name: "kbf_substitution", Note: fmt.Sprintf(
		"%d passes of every discriminator over the batched items: the substitution pools of the calibration.", calPasses)}
	for i, d := range e.discs {
		addPlanRequests(&substitution, d, calPasses*perPass, answerInput, expectedOutput(e.discAnswer[i], planKBFAnswerTokens*ipr, limitKBF))
	}
	return []PlanStep{generation, discrimination, stability, self, fresh, substitution}
}

// fc estimates prompt generation and the derivation, reference, holdout and
// substitute answers of every question.
func (e *registrationEstimator) fc() []PlanStep {
	fc := e.def.Suite.FC
	questions := e.opts.FCQuestions
	genOutput := int64(2 * questions * planFCPromptTokens)
	if profileReasons(e.profile) {
		genOutput += planGenerationReasoningTokens
	}
	genOutput = min(genOutput, int64(e.profile.Limits.Generation))
	generation := PlanStep{Name: "fc_generation", Note: fmt.Sprintf(
		"Asks the target for twice the %d prompts needed; usually %d requests, at most %d.", questions, planFCGenerationRequests, fcGenerationRounds)}
	addPlanRequests(&generation, e.target, planFCGenerationRequests,
		estimateTokens(probe.FCGenerationPrompt(2*questions, probe.FCDiversityHints[0])), genOutput)

	answerInput := estimateTokens(planFCPromptSample)
	answerOutput := expectedOutput(e.profile, planFCAnswerTokens, limitFC)
	derivation := PlanStep{Name: "fc_derivation", Note: fmt.Sprintf(
		"%d questions x %d answers of the target in fresh single-turn requests, used only to choose each question's categories and test columns; they are not counted in the reference fingerprint.", questions, fc.DerivationSamples)}
	addPlanRequests(&derivation, e.target, questions*fc.DerivationSamples, answerInput, answerOutput)
	reference := PlanStep{Name: "fc_reference", Note: fmt.Sprintf(
		"%d questions x %d further answers of the target in fresh single-turn requests: the reference fingerprint the audit answers are tested against.", questions, fc.ReferenceSamples)}
	addPlanRequests(&reference, e.target, questions*fc.ReferenceSamples, answerInput, answerOutput)
	holdout := PlanStep{Name: "fc_holdout", Note: fmt.Sprintf(
		"%d questions x %d more answers of the target: the honest pool of the calibration.", questions, fc.HoldoutSamples)}
	addPlanRequests(&holdout, e.target, questions*fc.HoldoutSamples, answerInput, answerOutput)
	substitution := PlanStep{Name: "fc_substitution", Note: fmt.Sprintf(
		"%d questions x %d answers of every discriminator: the substitution pools of the calibration.", questions, fc.SubstituteSamples)}
	for i, d := range e.discs {
		addPlanRequests(&substitution, d, questions*fc.SubstituteSamples, answerInput, expectedOutput(e.discAnswer[i], planFCAnswerTokens, limitFC))
	}
	return []PlanStep{generation, derivation, reference, holdout, substitution}
}

// l3 estimates the protocol probes.
func (e *registrationEstimator) l3() PlanStep {
	step := PlanStep{Name: "l3", Note: "One normal answer, one deliberately invalid request (rejected, not billed) and a long prompt of about 1,200 tokens sent twice to observe prompt caching. Reasoning-token statistics come from the KBF and FC answers."}
	output := expectedOutput(e.profile, planFCAnswerTokens, limitFC)
	addPlanRequests(&step, e.target, 1, estimateTokens(l3NormalPrompt), output)
	step.Requests++
	addPlanRequests(&step, e.target, 2, estimateTokens(l3CachePrompt("0000000000000000")), output)
	return step
}

// l0 estimates the signature self-check, which phase 1 runs for official
// OpenAI sources only.
func (e *registrationEstimator) l0() PlanStep {
	step := PlanStep{Name: "l0"}
	if !hasCountEndpoint(e.target) {
		step.Note = "Not run in phase 1 for this source: only official OpenAI references replay their own signed reasoning items."
		return step
	}
	addPlanRequests(&step, e.target, 1, planL0InputTokens, planL0OutputTokens)
	step.Requests += 2
	step.Note = fmt.Sprintf("One Responses request that mints a signed reasoning item (up to %d with effort escalation), then two free input-token counts with and without it; one short paid replay only when both counts are equal.",
		len(l0EffortLadder))
	return step
}

// addPlanRequests adds requests of ref with the given tokens per request.
func addPlanRequests(step *PlanStep, ref *model.FpReference, requests int, input, output int64) {
	if requests <= 0 {
		return
	}
	n := int64(requests)
	step.Requests += requests
	step.InputTokens += n * input
	step.OutputTokens += n * output
	step.CostUSD += tokenCostUSD(ref, n*input, n*output)
}

// estimateTokens is the expected input tokens of a one-message request with
// text: about four bytes of English per token plus the message overhead.
func estimateTokens(text string) int64 {
	return int64((len(text)+3)/4 + 8)
}

// expectedOutput is the expected output tokens of a short answer of visible
// tokens under profile p, capped at the output limit kind.
func expectedOutput(p ReferenceProfile, visible int, kind outputLimit) int64 {
	if profileReasons(p) {
		visible += planReasoningTokens
	}
	return int64(min(visible, profileLimit(p, kind)))
}

// profileReasons guesses whether answers under p reason: the audit
// parameters ask for a reasoning effort or thinking, or the output limits
// were sized for reasoning.
func profileReasons(p ReferenceProfile) bool {
	a := p.Audit
	return (a.ReasoningEffort != "" && a.ReasoningEffort != "none") ||
		(a.Thinking != "" && a.Thinking != "disabled") || p.Limits.KBF > 512
}

// hasCountEndpoint reports whether a reference's source counts input tokens
// for free (official OpenAI).
func hasCountEndpoint(ref *model.FpReference) bool {
	return ref.SourceType == SourceTypeOfficial && ref.Vendor == VendorOpenAI
}

// batchedItemCount is how many of items PartitionBatchItems keeps in
// batches of size with at least minSize items each.
func batchedItemCount(items, size, minSize int) int {
	if size < 1 || size < minSize {
		return 0
	}
	kept := items / size * size
	if rest := items % size; 2*rest >= size && rest >= minSize {
		kept += rest
	}
	return kept
}

func ceilDiv(n, d int) int {
	return (n + d - 1) / d
}

// planReference is the part of a reference row a plan depends on.
// UpdatedAt changes with every save, so it also covers a replaced API key.
type planReference struct {
	ID              int64   `json:"id"`
	ModelKey        string  `json:"model_key"`
	SourceType      string  `json:"source_type"`
	Vendor          string  `json:"vendor"`
	Protocol        string  `json:"protocol"`
	ChannelID       int     `json:"channel_id"`
	BaseURL         string  `json:"base_url"`
	ProviderOnly    string  `json:"provider_only"`
	ParamsProfile   string  `json:"params_profile"`
	PriceInputPerM  float64 `json:"price_input_per_m"`
	PriceOutputPerM float64 `json:"price_output_per_m"`
	Role            string  `json:"role"`
	Enabled         bool    `json:"enabled"`
	UpdatedAt       int64   `json:"updated_at"`
}

// planReferenceOf is the part of ref a plan hash covers.
func planReferenceOf(ref *model.FpReference) planReference {
	return planReference{
		ID: ref.Id, ModelKey: ref.ModelKey, SourceType: ref.SourceType, Vendor: ref.Vendor, Protocol: ref.Protocol,
		ChannelID: ref.ChannelId, BaseURL: ref.BaseURL, ProviderOnly: ref.ProviderOnly, ParamsProfile: ref.ParamsProfile,
		PriceInputPerM: ref.PriceInputPerM, PriceOutputPerM: ref.PriceOutputPerM, Role: ref.Role, Enabled: ref.Enabled,
		UpdatedAt: ref.UpdatedAt,
	}
}

// registrationPlanHash is the hex SHA-256 of the canonical JSON of what a
// plan depends on: the reference and discriminator rows, the resolved
// options, the settings and the method version.
func registrationPlanHash(ref *model.FpReference, discs []*model.FpReference, opts RegistrationOptions, settings RegistrationSettings, version *model.FpMethodVersion) (string, error) {
	input := struct {
		Reference      planReference        `json:"reference"`
		Discriminators []planReference      `json:"discriminators"`
		Options        RegistrationOptions  `json:"options"`
		Settings       RegistrationSettings `json:"settings"`
		MethodVersion  string               `json:"method_version"`
		SuiteHash      string               `json:"suite_hash"`
	}{
		Options:       opts,
		Settings:      settings,
		MethodVersion: version.Version,
		SuiteHash:     strings.ToLower(version.SuiteHash),
	}
	for i, ref := range append([]*model.FpReference{ref}, discs...) {
		row := planReferenceOf(ref)
		if i == 0 {
			input.Reference = row
		} else {
			input.Discriminators = append(input.Discriminators, row)
		}
	}
	canonical, err := CanonicalJSON(input)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}
