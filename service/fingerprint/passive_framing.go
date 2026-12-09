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
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/service/fingerprint/probe"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/tokenkit"

	"gorm.io/gorm"
)

// Token framing (dp §7): the per-message overhead an honest OpenAI chat
// upstream adds to the prompt tokens it reports. The passive token check
// compares a relayed reply's reported prompt tokens with the framing's
// expectation for the request's messages; the audits' usage_inconsistent
// rule uses the framing's L1 derivation as its gate.

// LayerFraming names the framing measurement in probe results, run request
// rows and registration options.
const LayerFraming = "framing"

// How a framing was obtained (TokenFraming.Method).
const (
	// FramingMethodL1Derived: computed from the baseline's L1 vector; only
	// one user message without an explicit effort can be checked.
	FramingMethodL1Derived = "l1_derived"
	// FramingMethodChatMeasured: measured with the chat requests of
	// RunFramingMeasurement; covers several messages and explicit efforts.
	FramingMethodChatMeasured = "chat_measured"
)

// Reasons a framed reply is not token-checked, next to the observer's own
// (relaycommon.TokenSkip*).
const (
	TokenSkipFramingSingleOnly = "framing_single_only"
	TokenSkipFramingEffort     = "framing_effort"
	TokenSkipFramingRole       = "framing_role"
	TokenSkipLongRun           = "long_run"
	TokenSkipTextBudget        = "text_budget"
)

// roleDeveloper is the OpenAI chat role that replaces system for some
// models; the OpenAI adaptor may rename a request's first system message to
// it.
const roleDeveloper = "developer"

// ErrFramingInconsistent is DeriveL1Framing's refusal: fewer than the
// required L1 strings agree on one overhead, so the model's tokenizer is
// not the one tokenkit counts with (or the vector is unusable).
var ErrFramingInconsistent = errors.New("framing_inconsistent")

// TokenFraming is the prompt-token framing of one reference model.
type TokenFraming struct {
	Method string `json:"method"`
	// TokenizerModel is the model name handed to tokenkit: the reference's
	// upstream model name (data, never a literal in code).
	TokenizerModel string `json:"tokenizer_model"`
	// C1ByEffort is, per reasoning effort ("" = effort absent), the prompt
	// tokens of [user:"x"] minus tok("x").
	C1ByEffort map[string]int `json:"c1_by_effort"`
	// RoleCost is the cost a_role of one message of the role; a missing
	// role is not eligible.
	RoleCost map[string]int `json:"role_cost"`
	// L1Agree is the number of L1 strings that agree with c1 (l1_derived).
	L1Agree int `json:"l1_agree"`
	// L1Consistent (chat_measured) says whether C1ByEffort[""] equals the
	// L1-derived c1 of the reference's baseline; nil when that derivation
	// is not available.
	L1Consistent *bool `json:"l1_consistent,omitempty"`
	Samples      int   `json:"samples"`
	CapturedAt   int64 `json:"captured_at"`
}

// Expected returns the prompt tokens an honest OpenAI chat upstream reports
// for the messages of in at its effort, or a skip reason. Let tok(t) be
// tokenkit.CountExact(TokenizerModel, t); any inexact count skips with
// long_run.
//
//   - l1_derived: exactly one user message (else framing_single_only) and no
//     explicit effort (else framing_effort): C1ByEffort[""] + tok(text).
//   - chat_measured: c0 = C1ByEffort[effort] − RoleCost["user"] (a missing
//     effort skips with framing_effort), plus RoleCost[role] + tok(text)
//     per message (a missing role skips with framing_role). A system
//     message is not eligible when the developer role costs differently,
//     because the OpenAI adaptor may rename it to developer.
func (f *TokenFraming) Expected(in *relaycommon.TokenCheckInput) (int, string) {
	if f == nil || in == nil {
		return 0, TokenSkipFramingRole
	}
	tok := func(text string) (int, bool) { return tokenkit.CountExact(f.TokenizerModel, text) }
	switch f.Method {
	case FramingMethodL1Derived:
		if len(in.Messages) != 1 || in.Messages[0].Role != RoleUser {
			return 0, TokenSkipFramingSingleOnly
		}
		c1, ok := f.C1ByEffort[""]
		if in.Effort != "" || !ok {
			return 0, TokenSkipFramingEffort
		}
		n, exact := tok(in.Messages[0].Text)
		if !exact {
			return 0, TokenSkipLongRun
		}
		return c1 + n, ""
	case FramingMethodChatMeasured:
		c1, ok := f.C1ByEffort[in.Effort]
		if !ok {
			return 0, TokenSkipFramingEffort
		}
		user, ok := f.RoleCost[RoleUser]
		if !ok {
			return 0, TokenSkipFramingRole
		}
		for _, m := range in.Messages {
			if _, ok := f.roleCost(m.Role); !ok {
				return 0, TokenSkipFramingRole
			}
		}
		expected := c1 - user
		for _, m := range in.Messages {
			cost, _ := f.roleCost(m.Role)
			n, exact := tok(m.Text)
			if !exact {
				return 0, TokenSkipLongRun
			}
			expected += cost + n
		}
		return expected, ""
	}
	return 0, TokenSkipFramingRole
}

// roleCost is the cost of one message of role, false when the role is not
// eligible.
func (f *TokenFraming) roleCost(role string) (int, bool) {
	cost, ok := f.RoleCost[role]
	if ok && role == RoleSystem {
		if developer, measured := f.RoleCost[roleDeveloper]; measured && developer != cost {
			return 0, false
		}
	}
	return cost, ok
}

// DeriveL1Framing derives the single-user-message framing from an OpenAI
// L1 vector (dp §7.2): for each public L1 string with a count above 0 and
// an exact local count, d = vector[id] − tok(text); c1 is the most frequent
// d (the smaller on ties). It is valid only when at least
// suite.Token.FramingMinL1Agree strings equal c1, else ErrFramingInconsistent.
// The result has C1ByEffort {"": c1} and no role costs.
func DeriveL1Framing(l1 *BaselineL1, tokenizerModel string, suite PassiveSuite) (TokenFraming, error) {
	if l1 == nil || len(l1.Vector) == 0 {
		return TokenFraming{}, ErrFramingInconsistent
	}
	counts := map[int]int{}
	samples := 0
	for _, s := range probe.L1Strings {
		v := l1.Vector[s.ID]
		if v <= 0 {
			continue
		}
		n, exact := tokenkit.CountExact(tokenizerModel, s.Text)
		if !exact {
			continue
		}
		counts[v-n]++
		samples++
	}
	c1, agree := 0, 0
	for d, k := range counts {
		if k > agree || k == agree && d < c1 {
			c1, agree = d, k
		}
	}
	if agree == 0 || agree < suite.Token.FramingMinL1Agree {
		return TokenFraming{}, ErrFramingInconsistent
	}
	return TokenFraming{
		Method:         FramingMethodL1Derived,
		TokenizerModel: tokenizerModel,
		C1ByEffort:     map[string]int{"": c1},
		RoleCost:       map[string]int{},
		L1Agree:        agree,
		Samples:        samples,
	}, nil
}

// baselineTokenizerModel is the model name a baseline's reference was asked
// with, which names its tokenizer.
func baselineTokenizerModel(data BaselineData) string {
	return data.Profile.RequestModel(data.ModelKey)
}

// framingAllowed reports whether a baseline may have a token framing: its
// tokenizer model counts exactly with an OpenAI encoding and its L1 vector
// was measured on an OpenAI source (dp §6.3).
func framingAllowed(data BaselineData, tokenizerModel string) bool {
	return data.L1 != nil && data.L1.Family == VendorOpenAI && tokenkit.ModelFamily(tokenizerModel) == tokenkit.FamilyOpenAI
}

// PassiveTokenFraming is the framing the passive token check uses for a
// baseline of reference referenceID (dp §6.3): the reference's active
// measured framing, else the L1 derivation, else nil (no token check). It
// is nil for a baseline framingAllowed refuses.
func PassiveTokenFraming(referenceID int64, data BaselineData, suite PassiveSuite) (*TokenFraming, error) {
	tokenizer := baselineTokenizerModel(data)
	if !framingAllowed(data, tokenizer) {
		return nil, nil
	}
	stored, err := model.GetActiveFpTokenFraming(referenceID)
	if err != nil {
		return nil, err
	}
	if stored != nil {
		var f TokenFraming
		if err := common.UnmarshalJsonStr(stored.Data, &f); err != nil {
			common.SysError(common.LogText("fingerprint token framing %d cannot be read; the L1 derivation is used: %v", stored.Id, err))
		} else if f.Method == FramingMethodChatMeasured && tokenkit.ModelFamily(f.TokenizerModel) == tokenkit.FamilyOpenAI {
			return &f, nil
		}
	}
	f, err := DeriveL1Framing(data.L1, tokenizer, suite)
	if err != nil {
		return nil, nil
	}
	return &f, nil
}

func init() {
	auditTokenFraming = auditUsageFraming
}

// auditUsageFraming is the token framing of the audits' usage_inconsistent
// rule (dr §7.6): the exact local count with the baseline's tokenizer,
// enabled only when DeriveL1Framing succeeds for the baseline, so a
// tokenkit encoding that does not match the model's tokenizer cannot raise
// false flags. The seam has no method argument, so the agreement threshold
// is the current method's.
func auditUsageFraming(data BaselineData) (func(text string) (int, bool), bool) {
	tokenizer := baselineTokenizerModel(data)
	if !framingAllowed(data, tokenizer) {
		return nil, false
	}
	if _, err := DeriveL1Framing(data.L1, tokenizer, DefaultPassiveSuite()); err != nil {
		return nil, false
	}
	return func(text string) (int, bool) { return tokenkit.CountExact(tokenizer, text) }, true
}

// ---------------------------------------------------------------------------
// Measured chat framing (dp §7.3)
// ---------------------------------------------------------------------------

// framingText is the content of every message of the measurement.
const framingText = "Hi"

const (
	// framingRepeats is how often each request is sent.
	framingRepeats = 2
	// framingMaxRetries bounds the retries of one repeat after an answer
	// without input tokens or a transient failure.
	framingMaxRetries = 3
	// framingProbeF1 prefixes the single-message requests; F1 alone sends
	// no effort, F1:<e> effort e.
	framingProbeF1 = "F1"
)

// framingEfforts are the efforts F1 is measured at ("" = effort absent).
var framingEfforts = []string{"", "none", "minimal", "low", "medium", "high", "xhigh"}

// framingProbe is one request of the measurement.
type framingProbe struct {
	ID     string
	Roles  []string
	Effort string
}

// framingF1ID is the probe id of F1 at effort.
func framingF1ID(effort string) string {
	if effort == "" {
		return framingProbeF1
	}
	return framingProbeF1 + ":" + effort
}

// framingProbes are the requests of the measurement for a reference whose
// audit parameters are audit: F1 at every effort of framingEfforts (and at
// the audit effort), then F5, F2, F3 and F4 at the audit effort.
func framingProbes(audit ParamsProfile) []framingProbe {
	efforts := slices.Clone(framingEfforts)
	if !slices.Contains(efforts, audit.ReasoningEffort) {
		efforts = append(efforts, audit.ReasoningEffort)
	}
	probes := make([]framingProbe, 0, len(efforts)+4)
	for _, e := range efforts {
		probes = append(probes, framingProbe{ID: framingF1ID(e), Roles: []string{RoleUser}, Effort: e})
	}
	a := audit.ReasoningEffort
	return append(probes,
		framingProbe{ID: "F5", Roles: []string{RoleUser, RoleUser}, Effort: a},
		framingProbe{ID: "F2", Roles: []string{RoleUser, RoleAssistant, RoleUser}, Effort: a},
		framingProbe{ID: "F3", Roles: []string{RoleSystem, RoleUser}, Effort: a},
		framingProbe{ID: "F4", Roles: []string{roleDeveloper, RoleUser}, Effort: a})
}

// framingRequest is the chat request of p for a reference with profile.
func framingRequest(p framingProbe, profile ReferenceProfile, modelKey string) ProbeRequest {
	params := cloneParams(profile.Audit)
	params.ReasoningEffort = p.Effort
	messages := make([]ProbeMessage, len(p.Roles))
	for i, role := range p.Roles {
		messages[i] = ProbeMessage{Role: role, Content: framingText}
	}
	return ProbeRequest{Protocol: ProtocolOpenAIChat, Model: profile.RequestModel(modelKey), Messages: messages,
		MaxTokens: profile.Limits.FC, Params: params}
}

// checkFramingSource checks that ref can be measured: an OpenAI reference
// that can answer a registration on the chat protocol.
func checkFramingSource(ref *model.FpReference) (ReferenceProfile, error) {
	if ref == nil {
		return ReferenceProfile{}, errors.New("fingerprint: nil reference")
	}
	if ref.Vendor != VendorOpenAI {
		return ReferenceProfile{}, common.NewMessage("Token framing measurements are only available for OpenAI references")
	}
	if err := checkRegistrationSource(ref); err != nil {
		return ReferenceProfile{}, err
	}
	if !ProtocolAvailable(ref.SourceType, ref.Vendor, ProtocolOpenAIChat) {
		return ReferenceProfile{}, common.NewMessage("Protocol {{protocol}} is not available for this source",
			map[string]any{"protocol": string(ProtocolOpenAIChat)})
	}
	return ReferenceProfileOf(ref)
}

// framingPlanStep estimates the measurement of ref: every request sent
// framingRepeats times at its worst case (the whole output limit).
func framingPlanStep(ref *model.FpReference, profile ReferenceProfile) PlanStep {
	step := PlanStep{Name: LayerFraming}
	probes := framingProbes(profile.Audit)
	for _, p := range probes {
		input, output := worstCaseTokens(framingRequest(p, profile, ref.ModelKey))
		addPlanRequests(&step, ref, framingRepeats, input, output)
	}
	step.Note = fmt.Sprintf("%d short chat requests (one to four messages of %q), each sent %d times, at the worst case of the whole output limit; up to %d retries of a call answered without input tokens.",
		len(probes), framingText, framingRepeats, framingMaxRetries)
	return step
}

// PlanFramingMeasurement estimates the measured chat framing of an OpenAI
// reference (dp §7.3) without calling any upstream: the requests, their
// worst-case tokens and cost, and the Hash an administrator confirms. It
// reuses the registration plan type; s nil reads the current settings. The
// worst case must fit registration_max_usd.
func PlanFramingMeasurement(ref *model.FpReference, s *operation_setting.FingerprintSetting) (RegistrationPlan, error) {
	if s == nil {
		s = operation_setting.GetFingerprintSetting()
	}
	profile, err := checkFramingSource(ref)
	if err != nil {
		return RegistrationPlan{}, err
	}
	settings := RegistrationSettings{
		KBFGenerationPerRequest:  s.KBFGenerationPerRequest,
		KBFMaxGenerationRounds:   s.KBFMaxGenerationRounds,
		Concurrency:              s.RegistrationConcurrency,
		RequestTimeoutSeconds:    s.RequestTimeoutSeconds,
		GenerationTimeoutSeconds: s.GenerationTimeoutSeconds,
	}
	if settings.RequestTimeoutSeconds < 1 {
		return RegistrationPlan{}, errors.New("fingerprint: registration settings must be positive")
	}
	step := framingPlanStep(ref, profile)
	plan := RegistrationPlan{
		ReferenceID:      ref.Id,
		ModelKey:         ref.ModelKey,
		DiscriminatorIDs: []int64{},
		Options:          RegistrationOptions{Layers: []string{LayerFraming}, KBFDomains: []string{}, MaxUSD: s.RegistrationMaxUSD},
		Settings:         settings,
		Steps:            []PlanStep{step},
		Requests:         step.Requests,
		InputTokens:      step.InputTokens,
		OutputTokens:     step.OutputTokens,
		CostUSD:          step.CostUSD,
		MaxUSD:           s.RegistrationMaxUSD,
	}
	if !(plan.MaxUSD >= plan.CostUSD) {
		return RegistrationPlan{}, common.NewMessage("Registration option {{name}} must be between {{min}} and {{max}}",
			map[string]any{"name": "max_usd", "min": plan.CostUSD, "max": maxRegistrationUSD})
	}
	plan.Hash, err = framingPlanHash(ref, plan.Options, settings)
	return plan, err
}

// framingPlanHash is the hex SHA-256 of the canonical JSON of what a
// framing plan depends on: the reference row, the options, the settings and
// the request set.
func framingPlanHash(ref *model.FpReference, opts RegistrationOptions, settings RegistrationSettings) (string, error) {
	profile, err := ReferenceProfileOf(ref)
	if err != nil {
		return "", err
	}
	ids := []string{}
	for _, p := range framingProbes(profile.Audit) {
		ids = append(ids, p.ID)
	}
	input := struct {
		Kind      string               `json:"kind"`
		Reference planReference        `json:"reference"`
		Options   RegistrationOptions  `json:"options"`
		Settings  RegistrationSettings `json:"settings"`
		Requests  []string             `json:"requests"`
		Repeats   int                  `json:"repeats"`
	}{
		Kind: model.FpRunKindFraming,
		Reference: planReference{
			ID: ref.Id, ModelKey: ref.ModelKey, SourceType: ref.SourceType, Vendor: ref.Vendor, Protocol: ref.Protocol,
			ChannelID: ref.ChannelId, BaseURL: ref.BaseURL, ProviderOnly: ref.ProviderOnly, ParamsProfile: ref.ParamsProfile,
			PriceInputPerM: ref.PriceInputPerM, PriceOutputPerM: ref.PriceOutputPerM, Role: ref.Role, Enabled: ref.Enabled,
			UpdatedAt: ref.UpdatedAt,
		},
		Options:  opts,
		Settings: settings,
		Requests: ids,
		Repeats:  framingRepeats,
	}
	canonical, err := CanonicalJSON(input)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}

// FramingProgress is the progress of a framing run (fp_runs.progress).
type FramingProgress struct {
	PlanHash string               `json:"plan_hash"`
	Settings RegistrationSettings `json:"settings"`
	MaxUSD   float64              `json:"max_usd"`
	// FramingID and FramingStatus name the fp_token_framings row the run
	// wrote; Reason says why it is invalid.
	FramingID     int64  `json:"framing_id,omitempty"`
	FramingStatus string `json:"framing_status,omitempty"`
	Reason        string `json:"reason,omitempty"`
	// Unsupported lists the probes the reference rejected.
	Unsupported []string `json:"unsupported,omitempty"`
}

// framingRunRows are the planned rows of a framing run: every request
// framingRepeats times, in probe order.
func framingRunRows(runID int64, probes []framingProbe, now int64) []model.FpRunRequest {
	rows := make([]model.FpRunRequest, 0, framingRepeats*len(probes))
	for _, p := range probes {
		for round := 1; round <= framingRepeats; round++ {
			rows = append(rows, model.FpRunRequest{RunId: runID, Seq: len(rows) + 1, Layer: LayerFraming,
				SlotRole: model.FpSlotRoleReference, ProbeId: p.ID, Round: round, CreatedAt: now})
		}
	}
	return rows
}

// CreateFramingRun turns a confirmed framing plan into a pending run: it
// recomputes the plan from the current reference row and settings, refuses
// when its hash is not planHash, and inserts the fp_runs row (kind framing,
// path reference, budget line framing, the budget day of now) and its
// planned fp_run_requests rows in one transaction. The caller starts the
// fingerprint_framing task with the run id.
func CreateFramingRun(ref *model.FpReference, planHash string) (*model.FpRun, error) {
	plan, err := PlanFramingMeasurement(ref, nil)
	if err != nil {
		return nil, err
	}
	if planHash == "" || plan.Hash != planHash {
		return nil, common.NewMessage("The estimate has changed, please review it again")
	}
	profile, err := ReferenceProfileOf(ref)
	if err != nil {
		return nil, err
	}
	now := CurrentDeps().Now().Unix()
	progress, err := common.Marshal(FramingProgress{PlanHash: plan.Hash, Settings: plan.Settings, MaxUSD: plan.MaxUSD})
	if err != nil {
		return nil, err
	}
	run := &model.FpRun{Kind: model.FpRunKindFraming, Path: model.FpPathReference, ModelKey: ref.ModelKey, ReferenceId: ref.Id,
		Status: model.FpRunStatusPending, PlanHash: plan.Hash, BudgetDay: BudgetDayStart(now), BudgetLine: model.FpBudgetLineFraming,
		Progress: string(progress), CreatedAt: now, LogIndex: model.FpLogIndexNone}
	err = model.DB.Transaction(func(tx *gorm.DB) error {
		if err := model.CreateFpRunTx(tx, run); err != nil {
			return err
		}
		return model.InsertFpRunRequests(tx, framingRunRows(run.Id, framingProbes(profile.Audit), now))
	})
	if err != nil {
		return nil, err
	}
	return run, nil
}

// framingOutcome is what the repeats of one request gave.
type framingOutcome struct {
	values   []int
	rejected int
	// noUsage counts repeats left without a valid input count after their
	// retries.
	noUsage int
}

// framingRunner executes one framing run.
type framingRunner struct {
	ctx      context.Context
	deps     Deps
	run      *model.FpRun
	ref      *model.FpReference
	profile  ReferenceProfile
	exec     ProbeExecutor
	price    Price
	progress FramingProgress
	spentUSD float64
	nextSeq  int
}

// errFramingInterrupted is the error of a framing run found running at
// its start: its worker died, and a measurement cannot be resumed.
var errFramingInterrupted = common.NewMessage("The framing measurement was interrupted; plan it again")

// RunFramingMeasurement executes the framing run runID (dp §7.3) through
// Deps.NewExecutor: every planned call is marked sent before it is made and
// completed after it with its charge (ChargeOf at the reference's list
// prices), an answer gets an fp_probe_results row (no text), and a call
// answered without input tokens or failing transiently is retried up to
// framingMaxRetries times as a new row. The resulting fp_token_framings
// row is active (the reference's previous active framing superseded), or
// invalid when two valid repeats differ ("reference source unstable") or a
// required request yields no value. The run then finishes, and is settled
// into pool registration, line framing, in the same transaction. A run
// found running (its worker died) is failed and settled with its sent but
// unanswered calls charged at their worst case; a finished run is left
// alone.
func RunFramingMeasurement(ctx context.Context, runID int64) (err error) {
	run, err := model.GetFpRun(runID)
	if err != nil {
		return err
	}
	if run.Kind != model.FpRunKindFraming {
		return fmt.Errorf("fingerprint: run %d is not a framing measurement", runID)
	}
	r := &framingRunner{ctx: ctx, deps: CurrentDeps(), run: run}
	switch run.Status {
	case model.FpRunStatusPending:
	case model.FpRunStatusRunning:
		return r.finish(model.FpRunStatusFailed, errFramingInterrupted, nil)
	default:
		return nil
	}
	if run.Progress != "" {
		if err := common.UnmarshalJsonStr(run.Progress, &r.progress); err != nil {
			return r.finish(model.FpRunStatusFailed, fmt.Errorf("fingerprint: decode the progress of run %d: %w", runID, err), nil)
		}
	}
	defer func() {
		if p := recover(); p != nil {
			common.SysError(common.LogText("fingerprint framing run %d panicked (%T)", runID, p))
			err = r.finish(model.FpRunStatusFailed, common.NewMessage("The registration stopped because of an internal error"), nil)
		}
	}()
	if err := r.prepare(); err != nil {
		return r.finish(model.FpRunStatusFailed, err, nil)
	}
	outcomes, err := r.measure()
	if err != nil {
		status := model.FpRunStatusFailed
		if errors.Is(err, context.Canceled) {
			status = model.FpRunStatusCancelled
		}
		return r.finish(status, err, nil)
	}
	framing, reason := measuredFraming(baselineTokenizerModel(BaselineData{ModelKey: r.ref.ModelKey, Profile: r.profile}),
		r.profile.Audit.ReasoningEffort, outcomes, r.now())
	framing.L1Consistent = r.l1Consistent(framing)
	for _, p := range framingProbes(r.profile.Audit) {
		if o := outcomes[p.ID]; o != nil && o.rejected == framingRepeats {
			r.progress.Unsupported = append(r.progress.Unsupported, p.ID)
		}
	}
	return r.finish(model.FpRunStatusSucceeded, nil, &framingResult{framing: framing, reason: reason})
}

func (r *framingRunner) now() int64 { return r.deps.Now().Unix() }

// prepare checks the confirmed plan against the current reference and
// settings, claims the run and builds the executor.
func (r *framingRunner) prepare() error {
	ref, err := model.GetFpReference(r.run.ReferenceId)
	if err != nil {
		return err
	}
	plan, err := PlanFramingMeasurement(ref, nil)
	if err != nil {
		return err
	}
	if plan.Hash != r.run.PlanHash {
		return common.NewMessage("The estimate has changed, please review it again")
	}
	r.ref, r.price = ref, Price{InPerM: ref.PriceInputPerM, OutPerM: ref.PriceOutputPerM, Basis: PriceBasisReferenceList}
	if r.profile, err = ReferenceProfileOf(ref); err != nil {
		return err
	}
	if r.progress.MaxUSD <= 0 {
		r.progress.MaxUSD = plan.MaxUSD
	}
	if r.progress.Settings.RequestTimeoutSeconds < 1 {
		r.progress.Settings = plan.Settings
	}
	claimed := false
	if err := model.DB.Transaction(func(tx *gorm.DB) (err error) {
		claimed, err = model.ClaimPendingFpRun(tx, r.run.Id, r.now())
		return err
	}); err != nil {
		return err
	}
	if !claimed {
		return fmt.Errorf("fingerprint: framing run %d is no longer pending", r.run.Id)
	}
	r.run.Status = model.FpRunStatusRunning
	if r.exec, err = r.deps.NewExecutor(ref); err != nil {
		return err
	}
	return nil
}

// measure sends the planned calls in order and returns what each request
// gave.
func (r *framingRunner) measure() (map[string]*framingOutcome, error) {
	rows, err := model.ListFpRunRequests(r.run.Id)
	if err != nil {
		return nil, err
	}
	probes := map[string]framingProbe{}
	for _, p := range framingProbes(r.profile.Audit) {
		probes[p.ID] = p
	}
	for _, row := range rows {
		r.nextSeq = max(r.nextSeq, row.Seq+1)
	}
	outcomes := map[string]*framingOutcome{}
	for _, row := range rows {
		if row.Status != model.FpRunRequestStatusPlanned || row.ParentSeq != 0 {
			continue
		}
		p, ok := probes[row.ProbeId]
		if !ok {
			return nil, fmt.Errorf("fingerprint: framing run %d has an unknown request %q", r.run.Id, row.ProbeId)
		}
		o := outcomes[p.ID]
		if o == nil {
			o = &framingOutcome{}
			outcomes[p.ID] = o
		}
		if err := r.repeat(row, framingRequest(p, r.profile, r.ref.ModelKey), o); err != nil {
			return nil, err
		}
	}
	return outcomes, nil
}

// repeat sends one repeat of a request, retrying on a new row after an
// answer without input tokens or a transient failure, and records the
// repeat's result in o.
func (r *framingRunner) repeat(row model.FpRunRequest, req ProbeRequest, o *framingOutcome) error {
	for retry := 0; ; retry++ {
		resp, sendErr, err := r.call(row, req)
		if err != nil {
			return err
		}
		class := ClassifyE2EFailure(resp, sendErr)
		switch {
		case class == FailureNone && resp.Usage.Input != nil && *resp.Usage.Input > 0:
			o.values = append(o.values, *resp.Usage.Input)
			return nil
		case resp.Status == 401 || resp.Status == 403 || resp.Status == 404 || resp.Status >= 300 && resp.Status < 400:
			return common.NewMessage("Reference {{id}} rejected the request with HTTP {{status}}: {{message}}",
				map[string]any{"id": r.ref.Id, "status": resp.Status, "message": upstreamDetail(upstreamFailure(resp))})
		case resp.Status >= 400 && resp.Status < 500 && resp.Status != 408 && resp.Status != 429:
			o.rejected++
			return nil
		}
		if retry == framingMaxRetries {
			if class == FailureNone {
				o.noUsage++
				return nil
			}
			reason := string(class)
			if sendErr != nil {
				reason = sendErr.Error()
			}
			return common.NewMessage("Reference {{id}} did not answer after {{attempts}} attempts: {{error}}",
				map[string]any{"id": r.ref.Id, "attempts": retry + 1, "error": reason})
		}
		if err := auditSleep(r.ctx, registrationRetryDelays[min(retry, len(registrationRetryDelays)-1)]); err != nil {
			return err
		}
		next := model.FpRunRequest{RunId: r.run.Id, Seq: r.nextSeq, Layer: LayerFraming, SlotRole: model.FpSlotRoleReference,
			ProbeId: row.ProbeId, Round: row.Round, Attempts: row.Attempts + 1, CreatedAt: r.now()}
		rows := []model.FpRunRequest{next}
		if err := model.InsertFpRunRequests(model.DB, rows); err != nil {
			return err
		}
		r.nextSeq++
		row = rows[0]
	}
}

// call makes one call of row: the row is marked sent first, then the
// request is sent and its outcome, charge and probe result written in one
// transaction that locks the run row first. err stops the run; sendErr is
// the executor's error, part of the outcome.
func (r *framingRunner) call(row model.FpRunRequest, req ProbeRequest) (resp ProbeResponse, sendErr, err error) {
	if err := r.ctx.Err(); err != nil {
		return resp, nil, err
	}
	worstIn, worstOut := worstCaseTokens(req)
	worst := (float64(worstIn)*r.price.InPerM + float64(worstOut)*r.price.OutPerM) / 1e6
	if r.spentUSD+worst > r.progress.MaxUSD {
		return resp, nil, common.NewMessage("The registration budget of {{max}} USD is exhausted", map[string]any{"max": r.progress.MaxUSD})
	}
	attempt := row.Attempts + 1
	var claimed bool
	if err := model.DB.Transaction(func(tx *gorm.DB) (err error) {
		claimed, err = model.ClaimFpRunRequest(tx, row.Id, attempt, r.now())
		return err
	}); err != nil {
		return resp, nil, err
	}
	if !claimed {
		return resp, nil, fmt.Errorf("fingerprint: framing run %d lost request %d", r.run.Id, row.Seq)
	}
	reqCtx, cancel := context.WithTimeout(r.ctx, time.Duration(r.progress.Settings.RequestTimeoutSeconds)*time.Second)
	resp, sendErr = r.exec.Do(reqCtx, req)
	cancel()
	charge := ChargeOf(req, resp, sendErr, r.price)
	r.spentUSD += charge.USD
	class := ClassifyE2EFailure(resp, sendErr)
	now := r.now()
	fields := map[string]any{"status": model.FpRunRequestStatusFailed, "http_status": resp.Status, "failure_class": string(class),
		"usage_state": UsageStateOf(resp, sendErr), "input_tokens": charge.InputTokens, "output_tokens": charge.OutputTokens,
		"cost_usd": charge.USD, "estimated": charge.Estimated, "done_at": now}
	if class == FailureNone {
		fields["status"] = model.FpRunRequestStatusAnswered
		if resp.Usage.Input == nil || *resp.Usage.Input <= 0 {
			fields["failure_class"] = "invalid_usage"
		}
	}
	err = model.DB.Transaction(func(tx *gorm.DB) error {
		if _, err := model.LockFpRun(tx, r.run.Id); err != nil {
			return err
		}
		if class == FailureNone {
			usage := resp.Usage
			results := []model.FpProbeResult{{RunId: r.run.Id, Layer: LayerFraming, Source: sourceTarget, ProbeId: row.ProbeId,
				Round: row.Round, RequestIdx: row.Seq, Match: model.FpMatchNotApplicable,
				Valid:       usage.Input != nil && *usage.Input > 0,
				InputTokens: tokenColumn(usage.Input), OutputTokens: tokenColumn(usage.Output), CachedTokens: tokenColumn(usage.Cached),
				ReasoningTokens: tokenColumn(usage.Reasoning), TtftMs: int(resp.TTFT.Milliseconds()),
				LatencyMs: int(resp.Latency.Milliseconds()), CreatedAt: now}}
			if err := model.InsertFpProbeResults(tx, results); err != nil {
				return err
			}
			fields["result_id"] = results[0].Id
		}
		done, err := model.CompleteFpRunRequest(tx, row.Id, attempt, fields)
		if err != nil {
			return err
		}
		if !done {
			return fmt.Errorf("fingerprint: framing run %d lost request %d", r.run.Id, row.Seq)
		}
		return model.AddFpRunUsage(tx, r.run.Id, model.FpRunUsageDelta{Tokens: charge.InputTokens + charge.OutputTokens,
			CostUsd: charge.USD, ProbesSent: 1})
	})
	return resp, sendErr, err
}

// l1Consistent compares the measured C1ByEffort[""] with the L1-derived c1
// of the reference's newest active or stale baseline; nil when there is no
// such baseline or no derivation.
func (r *framingRunner) l1Consistent(f TokenFraming) *bool {
	c1, ok := f.C1ByEffort[""]
	if !ok {
		return nil
	}
	baselines, err := model.ListFpBaselinesByStatusTx(model.DB, r.ref.ModelKey,
		[]string{model.FpBaselineStatusActive, model.FpBaselineStatusStale})
	if err != nil {
		return nil
	}
	for _, b := range baselines { // newest first
		if b.ReferenceId != r.ref.Id {
			continue
		}
		var data BaselineData
		if err := common.UnmarshalJsonStr(string(b.Data), &data); err != nil || !framingAllowed(data, f.TokenizerModel) {
			return nil
		}
		derived, err := DeriveL1Framing(data.L1, f.TokenizerModel, DefaultPassiveSuite())
		if err != nil {
			return nil
		}
		consistent := derived.C1ByEffort[""] == c1
		return &consistent
	}
	return nil
}

// measuredFraming computes the chat_measured framing from the outcomes of
// the requests (dp §7.3), with tok("Hi") counted for tokenizerModel. It
// returns the framing and, when it is not usable, the reason: a required
// request (F1 without effort and at the audit effort, F5, F2, F3) without
// a value, two valid repeats that differ ("unstable"), or a repeat without
// valid usage. A request both repeats rejected is unsupported: an F1
// effort is then not stored, and F4 leaves the developer role out.
func measuredFraming(tokenizerModel, auditEffort string, outcomes map[string]*framingOutcome, now int64) (TokenFraming, string) {
	f := TokenFraming{Method: FramingMethodChatMeasured, TokenizerModel: tokenizerModel, C1ByEffort: map[string]int{},
		RoleCost: map[string]int{}, CapturedAt: now}
	hi, exact := tokenkit.CountExact(tokenizerModel, framingText)
	if !exact || tokenkit.ModelFamily(tokenizerModel) != tokenkit.FamilyOpenAI {
		return f, "tokenizer_inexact"
	}
	values := map[string]int{}
	reason := ""
	ids := []string{}
	for id := range outcomes {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		o := outcomes[id]
		f.Samples += len(o.values)
		switch {
		case o.rejected == framingRepeats:
		case o.noUsage > 0 && reason == "":
			reason = "usage_missing:" + id
		case len(o.values) == framingRepeats && o.values[0] == o.values[1]:
			values[id] = o.values[0]
		case reason == "":
			reason = "unstable:" + id
		}
	}
	for _, e := range framingEfforts {
		if v, ok := values[framingF1ID(e)]; ok {
			f.C1ByEffort[e] = v - hi
		}
	}
	if v, ok := values[framingF1ID(auditEffort)]; ok {
		f.C1ByEffort[auditEffort] = v - hi
	}
	base, okBase := values[framingF1ID(auditEffort)]
	f5, ok5 := values["F5"]
	f2, ok2 := values["F2"]
	f3, ok3 := values["F3"]
	if okBase && ok5 {
		f.RoleCost[RoleUser] = f5 - base - hi
	}
	if ok5 && ok2 {
		f.RoleCost[RoleAssistant] = f2 - f5 - hi
	}
	if okBase && ok3 {
		f.RoleCost[RoleSystem] = f3 - base - hi
	}
	if f4, ok := values["F4"]; ok && okBase {
		f.RoleCost[roleDeveloper] = f4 - base - hi
	}
	if reason != "" {
		return f, reason
	}
	for _, id := range []string{framingF1ID(""), framingF1ID(auditEffort), "F5", "F2", "F3"} {
		if _, ok := values[id]; !ok {
			return f, "missing:" + id
		}
	}
	return f, ""
}

// framingResult is the framing a successful run stores.
type framingResult struct {
	framing TokenFraming
	reason  string
}

// finish ends the run with status (and the error of a failure), storing
// the framing of a measured run, and settles it, in one transaction that
// locks the run row first: the sent calls left without an outcome are
// failed and charged at their worst case, the planned ones skipped, the
// fp_token_framings row written, the run finished and settled into pool
// registration. It returns runErr.
func (r *framingRunner) finish(status string, runErr error, result *framingResult) error {
	now := r.now()
	// Read before the transaction: SQLite has one connection, which the
	// transaction holds.
	r.loadReference()
	text := ""
	if runErr != nil {
		text = runErr.Error()
		if utf8.RuneCountInString(text) > maxRunErrorRunes {
			text = string([]rune(text)[:maxRunErrorRunes])
		}
	}
	err := model.DB.Transaction(func(tx *gorm.DB) error {
		run, err := model.LockFpRun(tx, r.run.Id)
		if err != nil {
			return err
		}
		if run.Status != model.FpRunStatusPending && run.Status != model.FpRunStatusRunning {
			return nil
		}
		if run.Progress != "" && r.progress.PlanHash == "" {
			_ = common.UnmarshalJsonStr(run.Progress, &r.progress)
		}
		var usage model.FpRunUsageDelta
		rows, err := model.ListFpRunRequestsTx(tx, run.Id)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if row.Status != model.FpRunRequestStatusSent {
				continue
			}
			// The call was written and its answer lost: charged at the
			// worst case of its request.
			charge := RequestCharge{Estimated: true}
			if req, ok := r.rowRequest(row); ok {
				charge.InputTokens, charge.OutputTokens = worstCaseTokens(req)
				charge.USD = (float64(charge.InputTokens)*r.price.InPerM + float64(charge.OutputTokens)*r.price.OutPerM) / 1e6
			}
			done, err := model.CompleteFpRunRequest(tx, row.Id, row.Attempts, map[string]any{"status": model.FpRunRequestStatusFailed,
				"failure_class": string(failureInterrupted), "usage_state": model.FpUsageNone, "input_tokens": charge.InputTokens,
				"output_tokens": charge.OutputTokens, "cost_usd": charge.USD, "estimated": true, "done_at": now})
			if err != nil {
				return err
			}
			if done {
				usage.Tokens += charge.InputTokens + charge.OutputTokens
				usage.CostUsd += charge.USD
			}
		}
		if err := model.AddFpRunUsage(tx, run.Id, usage); err != nil {
			return err
		}
		if _, err := model.SkipPlannedFpRunRequests(tx, run.Id); err != nil {
			return err
		}
		if result != nil {
			data, err := common.Marshal(result.framing)
			if err != nil {
				return err
			}
			row := &model.FpTokenFraming{ReferenceId: run.ReferenceId, ModelKey: run.ModelKey, SourceType: r.ref.SourceType,
				Method: FramingMethodChatMeasured, Status: model.FpTokenFramingStatusActive, RunId: run.Id, Data: string(data),
				CapturedAt: now, CreatedAt: now}
			if result.reason != "" {
				row.Status = model.FpTokenFramingStatusInvalid
			}
			if err := model.StoreFpTokenFramingTx(tx, row); err != nil {
				return err
			}
			r.progress.FramingID, r.progress.FramingStatus, r.progress.Reason = row.Id, row.Status, result.reason
		}
		progress, err := common.Marshal(r.progress)
		if err != nil {
			return err
		}
		if err := model.UpdateFpRunTx(tx, run.Id, map[string]any{"status": status, "error": text, "finished_at": now,
			"progress": string(progress)}); err != nil {
			return err
		}
		_, err = SettleRun(tx, run.Id, now)
		return err
	})
	if err != nil {
		common.SysError(common.LogText("fingerprint framing run %d: cannot record its end: %v", r.run.Id, err))
		if runErr == nil {
			return err
		}
	}
	if runErr != nil {
		common.SysError(common.LogText("fingerprint framing run %d %s: %s", r.run.Id, status, text))
	}
	return runErr
}

// loadReference reads the run's reference, its profile and prices when
// prepare did not (a run found running); it leaves them unset when the
// reference cannot be read.
func (r *framingRunner) loadReference() {
	if r.ref != nil {
		return
	}
	ref, err := model.GetFpReference(r.run.ReferenceId)
	if err != nil {
		return
	}
	profile, err := ReferenceProfileOf(ref)
	if err != nil {
		return
	}
	r.ref, r.profile = ref, profile
	r.price = Price{InPerM: ref.PriceInputPerM, OutPerM: ref.PriceOutputPerM, Basis: PriceBasisReferenceList}
}

// rowRequest rebuilds the request of a run request row, false when the
// reference (see loadReference) or the probe is unknown.
func (r *framingRunner) rowRequest(row model.FpRunRequest) (ProbeRequest, bool) {
	if r.ref == nil {
		return ProbeRequest{}, false
	}
	for _, p := range framingProbes(r.profile.Audit) {
		if p.ID == row.ProbeId {
			return framingRequest(p, r.profile, r.ref.ModelKey), true
		}
	}
	return ProbeRequest{}, false
}
