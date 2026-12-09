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
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sync"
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
			// Every refresh of the framing cache reads it again: logged once.
			if _, logged := unreadableFramings.LoadOrStore(stored.Id, true); !logged {
				common.SysError(common.LogText("fingerprint token framing %d cannot be read; the L1 derivation is used: %v", stored.Id, err))
			}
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

// unreadableFramings holds the ids of the stored framings whose read error
// PassiveTokenFraming logged.
var unreadableFramings sync.Map

// passiveSuiteOr is *suite, or the default passive suite when the method
// has none (suite nil).
func passiveSuiteOr(suite *PassiveSuite) PassiveSuite {
	if suite == nil {
		return DefaultPassiveSuite()
	}
	return *suite
}

func init() {
	auditTokenFraming = auditUsageFraming
}

// auditUsageFraming is the token framing of the audits' usage_inconsistent
// rule (dr §7.6): the exact local count with the baseline's tokenizer,
// enabled only when DeriveL1Framing succeeds for the baseline under the
// passive suite of the run's method (suite; the default suite when the
// method has none), so a tokenkit encoding that does not match the model's
// tokenizer cannot raise false flags.
func auditUsageFraming(data BaselineData, suite *PassiveSuite) (func(text string) (int, bool), bool) {
	tokenizer := baselineTokenizerModel(data)
	if !framingAllowed(data, tokenizer) {
		return nil, false
	}
	if _, err := DeriveL1Framing(data.L1, tokenizer, passiveSuiteOr(suite)); err != nil {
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
	// ErrorMessage is the error of a failed run as a console message (key
	// and params), which the console translates; fp_runs.error keeps its
	// English text for the server log.
	ErrorMessage *common.Message `json:"error_message,omitempty"`
}

// framingRunRows are the planned rows of a framing measurement in run
// runID: every request framingRepeats times, in probe order, numbered from
// firstSeq.
func framingRunRows(runID int64, probes []framingProbe, firstSeq int, now int64) []model.FpRunRequest {
	rows := make([]model.FpRunRequest, 0, framingRepeats*len(probes))
	for _, p := range probes {
		for round := 1; round <= framingRepeats; round++ {
			rows = append(rows, model.FpRunRequest{RunId: runID, Seq: firstSeq + len(rows), Layer: LayerFraming,
				SlotRole: model.FpSlotRoleReference, ProbeId: p.ID, Round: round, CreatedAt: now})
		}
	}
	return rows
}

// CreateFramingRun turns a confirmed framing plan into a pending run: it
// recomputes the plan from the current reference row and settings and
// refuses when its hash is not planHash; then, in one transaction that
// locks the reference row, it refuses while a framing run of the reference
// is pending or running, and inserts the fp_runs row (kind framing, path
// reference, budget line framing; the budget day is the one the run starts
// on) and its planned fp_run_requests rows. The caller starts the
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
		Status: model.FpRunStatusPending, PlanHash: plan.Hash, BudgetLine: model.FpBudgetLineFraming,
		Progress: string(progress), CreatedAt: now, LogIndex: model.FpLogIndexNone}
	err = model.DB.Transaction(func(tx *gorm.DB) error {
		if err := model.LockFpReferenceTx(tx, ref.Id); err != nil {
			return err
		}
		running, err := model.HasActiveFpRunOfReferenceTx(tx, model.FpRunKindFraming, ref.Id)
		if err != nil {
			return err
		}
		if running {
			return common.NewMessage("A token framing measurement is already running")
		}
		if err := model.CreateFpRunTx(tx, run); err != nil {
			return err
		}
		return model.InsertFpRunRequests(tx, framingRunRows(run.Id, framingProbes(profile.Audit), 1, now))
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

// framingSession sends the calls of one framing measurement (dp §7.3) as
// the fp_run_requests rows (layer framing) of run runID: a planned row is
// marked sent before its request is sent and completed after it with its
// outcome and its charge (ChargeOf at the reference's list prices), an
// answer gets an fp_probe_results row (no text), and a call answered
// without input tokens or failing transiently is retried up to
// framingMaxRetries times as a new row. A framing run and the framing step
// of a registration both measure with it; they differ in how a call is
// budgeted (reserve, settle) and in what the run row records (standalone).
type framingSession struct {
	ctx     context.Context
	runID   int64
	ref     *model.FpReference
	profile ReferenceProfile
	exec    ProbeExecutor
	price   Price
	timeout time.Duration
	now     func() int64
	// reserve admits a call of worst-case cost worst before its row is
	// claimed; its error stops the measurement.
	reserve func(worst float64) error
	// settle follows every call reserve admitted, once its row records the
	// outcome, with the response, the executor's error and the row's
	// charge, all zero when the call was not sent. A call whose row stays
	// sent (its outcome could not be written) keeps its reservation: the
	// row is charged its worst case when it is closed
	// (closeLostFramingRows).
	settle func(worst float64, resp ProbeResponse, sendErr error, charge RequestCharge)
	// standalone is set for a framing run: a row is claimed only while the
	// run is running, the claim touches the run's heartbeat, and a charge
	// is added to the run's usage. A registration keeps its spending in its
	// own budget.
	standalone bool
	nextSeq    int
}

// worstCharge is the charge of req at its worst case (worstCaseTokens) at
// price.
func worstCharge(req ProbeRequest, price Price) RequestCharge {
	input, output := worstCaseTokens(req)
	return RequestCharge{InputTokens: input, OutputTokens: output, Estimated: true,
		USD: (float64(input)*price.InPerM + float64(output)*price.OutPerM) / 1e6}
}

// measure sends the planned framing rows of the run in order and returns
// what each request gave.
func (s *framingSession) measure() (map[string]*framingOutcome, error) {
	rows, err := model.ListFpRunRequests(s.runID)
	if err != nil {
		return nil, err
	}
	probes := map[string]framingProbe{}
	for _, p := range framingProbes(s.profile.Audit) {
		probes[p.ID] = p
	}
	for _, row := range rows {
		s.nextSeq = max(s.nextSeq, row.Seq+1)
	}
	outcomes := map[string]*framingOutcome{}
	for _, row := range rows {
		if row.Layer != LayerFraming || row.Status != model.FpRunRequestStatusPlanned || row.ParentSeq != 0 {
			continue
		}
		p, ok := probes[row.ProbeId]
		if !ok {
			return nil, fmt.Errorf("fingerprint: framing run %d has an unknown request %q", s.runID, row.ProbeId)
		}
		o := outcomes[p.ID]
		if o == nil {
			o = &framingOutcome{}
			outcomes[p.ID] = o
		}
		if err := s.repeat(row, framingRequest(p, s.profile, s.ref.ModelKey), o); err != nil {
			return nil, err
		}
	}
	return outcomes, nil
}

// repeat sends one repeat of a request, retrying on a new row after an
// answer without input tokens or a transient failure, and records the
// repeat's result in o.
func (s *framingSession) repeat(row model.FpRunRequest, req ProbeRequest, o *framingOutcome) error {
	for retry := 0; ; retry++ {
		resp, sendErr, err := s.call(row, req)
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
				map[string]any{"id": s.ref.Id, "status": resp.Status, "message": upstreamDetail(upstreamFailure(resp))})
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
				map[string]any{"id": s.ref.Id, "attempts": retry + 1, "error": reason})
		}
		if err := auditSleep(s.ctx, registrationRetryDelays[min(retry, len(registrationRetryDelays)-1)]); err != nil {
			return err
		}
		next := model.FpRunRequest{RunId: s.runID, Seq: s.nextSeq, Layer: LayerFraming, SlotRole: model.FpSlotRoleReference,
			ProbeId: row.ProbeId, Round: row.Round, Attempts: row.Attempts + 1, CreatedAt: s.now()}
		rows := []model.FpRunRequest{next}
		if err := model.InsertFpRunRequests(model.DB, rows); err != nil {
			return err
		}
		s.nextSeq++
		row = rows[0]
	}
}

// call makes one call of row: reserve admits it, the row is marked sent,
// the request is sent, the outcome, charge and probe result are written in
// one transaction (for a framing run, one that locks the run row first),
// and settle gets the outcome. err stops the measurement; sendErr is the
// executor's error, part of the outcome.
func (s *framingSession) call(row model.FpRunRequest, req ProbeRequest) (resp ProbeResponse, sendErr, err error) {
	if err := s.ctx.Err(); err != nil {
		return resp, nil, err
	}
	worst := worstCharge(req, s.price).USD
	if err := s.reserve(worst); err != nil {
		return resp, nil, err
	}
	attempt := row.Attempts + 1
	claimed, err := s.claim(row, attempt)
	if err != nil || !claimed {
		s.settle(worst, ProbeResponse{}, nil, RequestCharge{})
		if err == nil {
			err = fmt.Errorf("fingerprint: framing run %d lost request %d", s.runID, row.Seq)
		}
		return resp, nil, err
	}
	reqCtx, cancel := context.WithTimeout(s.ctx, s.timeout)
	resp, sendErr = s.exec.Do(reqCtx, req)
	cancel()
	charge := usageCharge(req, resp, sendErr, s.price)
	class := ClassifyE2EFailure(resp, sendErr)
	now := s.now()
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
		if s.standalone {
			if _, err := model.LockFpRun(tx, s.runID); err != nil {
				return err
			}
		}
		if class == FailureNone {
			usage := resp.Usage
			results := []model.FpProbeResult{{RunId: s.runID, Layer: LayerFraming, Source: sourceTarget, ProbeId: row.ProbeId,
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
			return fmt.Errorf("fingerprint: framing run %d lost request %d", s.runID, row.Seq)
		}
		if !s.standalone {
			return nil
		}
		return model.AddFpRunUsage(tx, s.runID, model.FpRunUsageDelta{Tokens: charge.InputTokens + charge.OutputTokens,
			CostUsd: charge.USD, ProbesSent: 1})
	})
	if err != nil {
		// The row stays sent with the reservation, and closing it charges
		// its worst case: settling the answer as well would count it twice.
		return resp, sendErr, err
	}
	s.settle(worst, resp, sendErr, charge)
	return resp, sendErr, nil
}

// claim marks row sent for attempt. For a framing run it does so only
// while the run is running (a run the maintenance failed as stale stops
// its worker) and touches the run's heartbeat in the same transaction.
func (s *framingSession) claim(row model.FpRunRequest, attempt int) (bool, error) {
	now := s.now()
	claimed := false
	err := model.DB.Transaction(func(tx *gorm.DB) (err error) {
		if s.standalone {
			run, err := model.LockFpRun(tx, s.runID)
			if err != nil || run.Status != model.FpRunStatusRunning {
				return err
			}
		}
		if claimed, err = model.ClaimFpRunRequest(tx, row.Id, attempt, now); err != nil || !claimed || !s.standalone {
			return err
		}
		return model.UpdateFpRunTx(tx, s.runID, map[string]any{"heartbeat_at": now})
	})
	return claimed && err == nil, err
}

// framingRowRequest rebuilds the request of a framing row of a reference
// with profile, false when the reference is unknown (nil) or the probe is.
func framingRowRequest(ref *model.FpReference, profile ReferenceProfile, row model.FpRunRequest) (ProbeRequest, bool) {
	if ref == nil {
		return ProbeRequest{}, false
	}
	for _, p := range framingProbes(profile.Audit) {
		if p.ID == row.ProbeId {
			return framingRequest(p, profile, ref.ModelKey), true
		}
	}
	return ProbeRequest{}, false
}

// closeLostFramingRows closes, with tx, the framing rows of run runID
// (rows, as read with tx) that an interrupted measurement left: a row sent
// without an outcome is failed and charged at the worst case of its
// request, its answer being lost, and a planned row is skipped. ref (nil
// when it cannot be read) and profile rebuild the requests. It returns what
// the failed rows add to the run's usage.
func closeLostFramingRows(tx *gorm.DB, runID int64, rows []model.FpRunRequest, ref *model.FpReference, profile ReferenceProfile, price Price, now int64) (model.FpRunUsageDelta, error) {
	var usage model.FpRunUsageDelta
	for _, row := range rows {
		if row.Layer != LayerFraming || row.Status != model.FpRunRequestStatusSent {
			continue
		}
		charge := RequestCharge{Estimated: true}
		if req, ok := framingRowRequest(ref, profile, row); ok {
			charge = worstCharge(req, price)
		}
		done, err := model.CompleteFpRunRequest(tx, row.Id, row.Attempts, map[string]any{"status": model.FpRunRequestStatusFailed,
			"failure_class": string(failureInterrupted), "usage_state": model.FpUsageNone, "input_tokens": charge.InputTokens,
			"output_tokens": charge.OutputTokens, "cost_usd": charge.USD, "estimated": true, "done_at": now})
		if err != nil {
			return usage, err
		}
		if done {
			usage.Tokens += charge.InputTokens + charge.OutputTokens
			usage.CostUsd += charge.USD
		}
	}
	_, err := model.SkipPlannedFpRunRequestsOfLayer(tx, runID, LayerFraming)
	return usage, err
}

// framingUnsupported lists the probes whose every repeat the reference
// rejected.
func framingUnsupported(probes []framingProbe, outcomes map[string]*framingOutcome) []string {
	var ids []string
	for _, p := range probes {
		if o := outcomes[p.ID]; o != nil && o.rejected == framingRepeats {
			ids = append(ids, p.ID)
		}
	}
	return ids
}

// framingL1Consistent compares the measured C1ByEffort[""] of f with the
// c1 DeriveL1Framing derives under suite from the L1 vector of data; nil
// when f has no such value or the baseline allows no derivation.
func framingL1Consistent(f TokenFraming, data BaselineData, suite PassiveSuite) *bool {
	c1, ok := f.C1ByEffort[""]
	if !ok || !framingAllowed(data, f.TokenizerModel) {
		return nil
	}
	derived, err := DeriveL1Framing(data.L1, f.TokenizerModel, suite)
	if err != nil {
		return nil
	}
	consistent := derived.C1ByEffort[""] == c1
	return &consistent
}

// framingResult is a measured framing and, when it is not usable, why. A
// registration keeps it in its working state until its finalize step
// stores it.
type framingResult struct {
	Framing TokenFraming `json:"framing"`
	Reason  string       `json:"reason,omitempty"`
	// Unsupported lists the probes the reference rejected.
	Unsupported []string `json:"unsupported,omitempty"`
}

// row is the fp_token_framings row of the result for reference ref,
// measured by run runID: active, or invalid when the result has a reason.
func (res *framingResult) row(ref *model.FpReference, runID, now int64) (*model.FpTokenFraming, error) {
	data, err := common.Marshal(res.Framing)
	if err != nil {
		return nil, err
	}
	row := &model.FpTokenFraming{ReferenceId: ref.Id, ModelKey: ref.ModelKey, SourceType: ref.SourceType,
		Method: FramingMethodChatMeasured, Status: model.FpTokenFramingStatusActive, RunId: runID, Data: string(data),
		CapturedAt: cmp.Or(res.Framing.CapturedAt, now), CreatedAt: now}
	if res.Reason != "" {
		row.Status = model.FpTokenFramingStatusInvalid
	}
	return row, nil
}

// stepFraming measures the target's chat framing (dp §7.3) when the plan
// has the framing layer. The calls are rows of the registration run, made
// as a framing run makes them, but admitted and settled by the
// registration's budget (answerCost); the framing stays in the working
// state until stepFinalize stores it. A measurement cannot be resumed: a
// step an earlier attempt left unfinished first closes that attempt's rows
// (closeLostFramingRows) and then measures again from the start.
func (r *registrationRun) stepFraming() error {
	if !r.layer(LayerFraming) || r.done(stepFraming) {
		return nil
	}
	r.begin(stepFraming)
	t := r.target
	probes := framingProbes(t.own.Audit)
	price := Price{InPerM: t.ref.PriceInputPerM, OutPerM: t.ref.PriceOutputPerM, Basis: PriceBasisReferenceList}
	now := r.now()
	_, tokens := r.budget.totals()
	var lost model.FpRunUsageDelta
	err := model.DB.Transaction(func(tx *gorm.DB) error {
		rows, err := model.ListFpRunRequestsTx(tx, r.run.Id)
		if err != nil {
			return err
		}
		// The rows of an earlier attempt were charged in the registration's
		// budget, which a resumed run starts from its recorded ceiling. A
		// row that attempt left sent is closed at its worst case: the
		// reservation it kept holds that USD already, but no tokens, so
		// its tokens are added to the run's here.
		if lost, err = closeLostFramingRows(tx, r.run.Id, rows, t.ref, t.own, price, now); err != nil {
			return err
		}
		if lost.Tokens > 0 {
			if err := model.UpdateFpRunTx(tx, r.run.Id, map[string]any{"tokens_used": tokens + lost.Tokens}); err != nil {
				return err
			}
		}
		next := 1
		for _, row := range rows {
			next = max(next, row.Seq+1)
		}
		return model.InsertFpRunRequests(tx, framingRunRows(r.run.Id, probes, next, now))
	})
	if err != nil {
		return err
	}
	r.budget.mu.Lock()
	r.budget.tokens += lost.Tokens
	r.budget.mu.Unlock()
	s := &framingSession{ctx: r.ctx, runID: r.run.Id, ref: t.ref, profile: t.own, exec: t.exec, price: price,
		timeout: time.Duration(r.progress.Settings.RequestTimeoutSeconds) * time.Second, now: r.now,
		reserve: func(worst float64) error { return r.budget.reserve(r.ctx, worst) },
		settle: func(worst float64, resp ProbeResponse, sendErr error, _ RequestCharge) {
			usd, input, output := answerCost(t.ref, resp, sendErr, worst)
			r.budget.settle(worst, usd, input, output)
			r.advance(1)
		}}
	outcomes, err := s.measure()
	if err != nil {
		return err
	}
	data := BaselineData{ModelKey: t.ref.ModelKey, Profile: t.own, L1: r.state.L1[sourceTarget]}
	framing, reason := measuredFraming(baselineTokenizerModel(data), t.own.Audit.ReasoningEffort, outcomes, r.now())
	framing.L1Consistent = framingL1Consistent(framing, data, passiveSuiteOr(r.def.Suite.Passive))
	r.state.Framing = &framingResult{Framing: framing, Reason: reason, Unsupported: framingUnsupported(probes, outcomes)}
	return r.commitStep(stepFraming, stepCommit{})
}

// framingRow is the fp_token_framings row of the framing the run measured,
// which stepFinalize stores; nil without the framing layer.
func (r *registrationRun) framingRow() (*model.FpTokenFraming, error) {
	if r.state.Framing == nil {
		return nil, nil
	}
	return r.state.Framing.row(r.target.ref, r.run.Id, r.now())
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
}

// ErrFramingClaimLost is RunFramingMeasurement's error for a run that was
// no longer pending when it tried to start it: another worker started it,
// or it was cancelled or failed in between. The run is left alone.
var ErrFramingClaimLost = errors.New("fingerprint: the framing run is no longer pending")

// errFramingInterrupted is the error of a framing run whose worker died:
// a measurement cannot be resumed.
var errFramingInterrupted = common.NewMessage("The framing measurement was interrupted; plan it again")

// RunFramingMeasurement executes the framing run runID (dp §7.3) through
// Deps.NewExecutor with a framingSession, after claiming the pending run
// and booking it on the budget day it starts on; the run's heartbeat is
// touched with every call. The resulting fp_token_framings row is active
// (the reference's previous active framing superseded), or invalid when
// two valid repeats differ ("reference source unstable") or a required
// request yields no value. The run then finishes, and is settled into pool
// registration, line framing, in the same transaction.
//
// A run that is no longer pending when it is claimed is left alone
// (ErrFramingClaimLost). A run found running belongs to another worker
// unless it is stale (framingRunStale): only then is it failed, with
// errFramingInterrupted returned, and settled with its sent but unanswered
// calls charged at their worst case; a running run that is not stale, and
// a finished run, are left alone (nil).
func RunFramingMeasurement(ctx context.Context, runID int64) error {
	run, err := model.GetFpRun(runID)
	if err != nil {
		return err
	}
	if run.Kind != model.FpRunKindFraming {
		return fmt.Errorf("fingerprint: run %d is not a framing measurement", runID)
	}
	return runFramingMeasurement(ctx, run)
}

// runFramingMeasurement is RunFramingMeasurement for the framing run as it
// was read.
func runFramingMeasurement(ctx context.Context, run *model.FpRun) (err error) {
	runID := run.Id
	r := &framingRunner{ctx: ctx, deps: CurrentDeps(), run: run}
	switch run.Status {
	case model.FpRunStatusPending:
	case model.FpRunStatusRunning:
		ended, err := r.end(model.FpRunStatusFailed, errFramingInterrupted, nil, r.now(), framingRunStale)
		if err != nil || !ended {
			return err
		}
		return errFramingInterrupted
	default:
		return nil
	}
	claimed, err := r.claim()
	if err != nil {
		return err
	}
	if !claimed {
		return ErrFramingClaimLost
	}
	defer func() {
		if p := recover(); p != nil {
			common.SysError(common.LogText("fingerprint framing run %d panicked (%T)", runID, p))
			err = r.finish(model.FpRunStatusFailed, common.NewMessage("The framing measurement stopped because of an internal error"), nil)
		}
	}()
	if err := r.prepare(); err != nil {
		return r.finish(model.FpRunStatusFailed, err, nil)
	}
	outcomes, err := r.session().measure()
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
	r.progress.Unsupported = framingUnsupported(framingProbes(r.profile.Audit), outcomes)
	return r.finish(model.FpRunStatusSucceeded, nil, &framingResult{Framing: framing, Reason: reason})
}

func (r *framingRunner) now() int64 { return r.deps.Now().Unix() }

// framingRunStale reports whether a framing run's worker is gone at now: a
// running run whose heartbeat (or start) is older than
// orphanHeartbeatSeconds, or a pending run created that long ago that no
// worker started.
func framingRunStale(run *model.FpRun, now int64) bool {
	cut := now - orphanHeartbeatSeconds
	switch run.Status {
	case model.FpRunStatusRunning:
		return max(run.HeartbeatAt, run.StartedAt) < cut
	case model.FpRunStatusPending:
		return run.CreatedAt < cut
	}
	return false
}

// claim moves the pending run to running and books it on the budget day it
// starts on, false when it is no longer pending.
func (r *framingRunner) claim() (bool, error) {
	now := r.now()
	claimed := false
	err := model.DB.Transaction(func(tx *gorm.DB) (err error) {
		if claimed, err = model.ClaimPendingFpRun(tx, r.run.Id, now); err != nil || !claimed {
			return err
		}
		return model.UpdateFpRunTx(tx, r.run.Id, map[string]any{"budget_day": BudgetDayStart(now)})
	})
	if err != nil || !claimed {
		return false, err
	}
	r.run.Status, r.run.StartedAt, r.run.HeartbeatAt, r.run.BudgetDay = model.FpRunStatusRunning, now, now, BudgetDayStart(now)
	return true, nil
}

// prepare reads the claimed run's progress, checks the confirmed plan
// against the current reference and settings and builds the executor.
func (r *framingRunner) prepare() error {
	if r.run.Progress != "" {
		if err := common.UnmarshalJsonStr(r.run.Progress, &r.progress); err != nil {
			return fmt.Errorf("fingerprint: decode the progress of run %d: %w", r.run.Id, err)
		}
	}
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
	r.exec, err = r.deps.NewExecutor(ref)
	return err
}

// session is the framingSession of the run: the run's own spending against
// the plan's cap admits a call.
func (r *framingRunner) session() *framingSession {
	return &framingSession{ctx: r.ctx, runID: r.run.Id, ref: r.ref, profile: r.profile, exec: r.exec, price: r.price,
		timeout: time.Duration(r.progress.Settings.RequestTimeoutSeconds) * time.Second, now: r.now, standalone: true,
		reserve: func(worst float64) error {
			if r.spentUSD+worst > r.progress.MaxUSD {
				return common.NewMessage("The registration budget of {{max}} USD is exhausted", map[string]any{"max": r.progress.MaxUSD})
			}
			return nil
		},
		settle: func(_ float64, _ ProbeResponse, _ error, charge RequestCharge) { r.spentUSD += charge.USD },
	}
}

// l1Consistent compares the measured C1ByEffort[""] with the L1-derived c1
// of the reference's newest active or stale baseline, under the active
// method's passive suite (the default one when it has none); nil when there
// is no such baseline or no derivation.
func (r *framingRunner) l1Consistent(f TokenFraming) *bool {
	if _, ok := f.C1ByEffort[""]; !ok {
		return nil
	}
	baselines, err := model.ListFpBaselinesByStatusTx(model.DB, r.ref.ModelKey,
		[]string{model.FpBaselineStatusActive, model.FpBaselineStatusStale})
	if err != nil {
		return nil
	}
	suite, _, err := activePassiveSuite()
	if err != nil {
		suite = nil
	}
	for _, b := range baselines { // newest first
		if b.ReferenceId != r.ref.Id {
			continue
		}
		var data BaselineData
		if err := common.UnmarshalJsonStr(string(b.Data), &data); err != nil {
			return nil
		}
		return framingL1Consistent(f, data, passiveSuiteOr(suite))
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

// finish ends the run (end) and returns runErr, or the error of recording
// the end of a successful run.
func (r *framingRunner) finish(status string, runErr error, result *framingResult) error {
	_, err := r.end(status, runErr, result, r.now(), nil)
	if runErr != nil {
		return runErr
	}
	return err
}

// end ends the run at now with status (and the error of a failure),
// storing the framing of a measured run, and settles it, in one
// transaction that locks the run row first: the framing rows left without
// an outcome are closed (closeLostFramingRows) and charged to the run, the
// fp_token_framings row written, the run finished and settled into pool
// registration. A run that is no longer pending or running is left alone,
// and so is one guard refuses (nil accepts any). It reports whether it
// ended the run; err is the error of the transaction, which is logged.
func (r *framingRunner) end(status string, runErr error, result *framingResult, now int64, guard func(run *model.FpRun, now int64) bool) (bool, error) {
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
	ended := false
	err := model.DB.Transaction(func(tx *gorm.DB) error {
		run, err := model.LockFpRun(tx, r.run.Id)
		if err != nil {
			return err
		}
		if run.Status != model.FpRunStatusPending && run.Status != model.FpRunStatusRunning {
			return nil
		}
		if guard != nil && !guard(run, now) {
			return nil
		}
		if run.Progress != "" && r.progress.PlanHash == "" {
			_ = common.UnmarshalJsonStr(run.Progress, &r.progress)
		}
		rows, err := model.ListFpRunRequestsTx(tx, run.Id)
		if err != nil {
			return err
		}
		usage, err := closeLostFramingRows(tx, run.Id, rows, r.ref, r.profile, r.price, now)
		if err != nil {
			return err
		}
		if err := model.AddFpRunUsage(tx, run.Id, usage); err != nil {
			return err
		}
		if result != nil {
			row, err := result.row(r.ref, run.Id, now)
			if err != nil {
				return err
			}
			if err := model.StoreFpTokenFramingTx(tx, row); err != nil {
				return err
			}
			r.progress.FramingID, r.progress.FramingStatus, r.progress.Reason = row.Id, row.Status, result.Reason
		}
		var message *common.Message
		errors.As(runErr, &message)
		r.progress.ErrorMessage = message
		progress, err := common.Marshal(r.progress)
		if err != nil {
			return err
		}
		if err := model.UpdateFpRunTx(tx, run.Id, map[string]any{"status": status, "error": text, "finished_at": now,
			"progress": string(progress)}); err != nil {
			return err
		}
		if _, err := SettleRun(tx, run.Id, now); err != nil {
			return err
		}
		ended = true
		return nil
	})
	if err != nil {
		common.SysError(common.LogText("fingerprint framing run %d: cannot record its end: %v", r.run.Id, err))
		return false, err
	}
	if ended && runErr != nil {
		common.SysError(common.LogText("fingerprint framing run %d %s: %s", r.run.Id, status, text))
	}
	return ended, nil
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

// failStaleFramingRuns fails, as interrupted, the framing runs whose worker
// is gone at now (framingRunStale, checked again under the run's row lock),
// settling each with its lost calls charged at their worst case, and
// returns how many it failed. It goes on past a run it cannot end.
func failStaleFramingRuns(ctx context.Context, now int64) (int, error) {
	runs, err := model.ListFpRunsByStatus([]string{model.FpRunKindFraming},
		[]string{model.FpRunStatusPending, model.FpRunStatusRunning}, maintenanceSettleLimit)
	if err != nil {
		return 0, err
	}
	failed := 0
	var errs []error
	for i := range runs {
		if err := ctx.Err(); err != nil {
			return failed, errors.Join(append(errs, err)...)
		}
		if !framingRunStale(&runs[i], now) {
			continue
		}
		r := &framingRunner{ctx: ctx, deps: CurrentDeps(), run: &runs[i]}
		ended, err := r.end(model.FpRunStatusFailed, errFramingInterrupted, nil, now, framingRunStale)
		if err != nil {
			errs = append(errs, err)
		}
		if ended {
			failed++
		}
	}
	return failed, errors.Join(errs...)
}
