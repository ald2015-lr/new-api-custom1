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
	"fmt"
	"math"
	"net/url"
	"slices"
	"strconv"

	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/judge"
	"github.com/QuantumNous/new-api/service/fingerprint/probe"
)

// The requests of each audit layer and when their answers count (dr §7):
// what is sent, what makes an answer valid, which failures are retried and
// until when, which stop the run, and which answers the usage consistency
// rule may read. Everything here is pure; the tick engine sends and records.

// Reasons a run is refused at its start (fp_runs.decision_reason of a
// cancelled run; dr §6.2).
const (
	AuditGateDisabled           = "disabled"
	AuditGateLabInstance        = "lab_instance"
	AuditGateNotLab             = "not_lab"
	AuditGateNoBaseline         = "no_baseline"
	AuditGateBaselineStale      = "baseline_stale"
	AuditGateMethodIncompatible = "method_incompatible"
	AuditGateTargetDisabled     = "target_disabled"
	AuditGateEvalKeyMissing     = "eval_key_missing"
	// AuditGateFillersUnavailable refuses a probe_aware evaluation run whose
	// fillers the corpora cannot supply in full.
	AuditGateFillersUnavailable = "fillers_unavailable"
	AuditGateLogNotReady        = "log_not_ready"
	AuditGateBankLow            = "bank_low"
	AuditGateNoFreshBatches     = "no_fresh_batches"
	AuditGateAccountMissing     = "account_missing"
	AuditGateBudget             = "budget"
	AuditGateDeferredPastDay    = "deferred_past_day"
	AuditGateMissedSchedule     = "missed_schedule"
	// AuditGateReferenceUnpriced: the caps are in USD and the baseline
	// reference has no list price on a side, or was deleted
	// (referenceUnpriced); a confirm runs with the notice instead.
	AuditGateReferenceUnpriced = "reference_unpriced"
	// AuditGateE2ENotConfigured: the end-to-end origin does not resolve (no
	// valid e2e_base_url, or an invalid lab origin), so audits fail closed.
	AuditGateE2ENotConfigured = "e2e_not_configured"
	// AuditGateNameInvalidForProtocol: the target is audited on the Gemini
	// path (the baseline's protocol or the target's audit protocol is
	// gemini) and its public name cannot be sent there
	// (GeminiModelNameValid).
	AuditGateNameInvalidForProtocol = "name_invalid_for_protocol"
)

// Reasons a started run stops (fp_runs.decision_reason; dr §6.6).
const (
	AuditStopAccountUnauthorized  = "audit_account_unauthorized"
	AuditStopAccountUnfunded      = "audit_account_unfunded"
	AuditStopAccountTampered      = "audit_account_tampered"
	AuditStopReferenceGroupLeak   = "reference_group_leak"
	AuditStopStopped              = "audit_stopped"
	AuditStopOriginRedirect       = "e2e_origin_redirect"
	AuditStopNetworkRefused       = "e2e_network_refused"
	AuditStopAccountKeyUnreadable = "audit_account_key_unreadable"
	AuditStopModelUnavailable     = "model_unavailable"
	AuditStopCancelled            = "cancelled"
	AuditStopBudgetExhausted      = "budget_exhausted"
	AuditStopInternalError        = "internal_error"
	AuditStopInterrupted          = "interrupted"
)

// Reasons a layer of a run is skipped (AuditRecord.Skipped).
const (
	AuditSkipNoFreshBatch         = "no_fresh_batch"
	AuditSkipBatchRevealed        = "batch_revealed"
	AuditSkipStrictOff            = "strict_off"
	AuditSkipNoLineupPool         = "no_lineup_pool"
	AuditSkipReferenceUnavailable = "reference_unavailable"
	AuditSkipBudget               = "budget"
	AuditSkipVendorUnsupported    = "vendor_unsupported"
)

// Reasons beyond AnswerText's that make an audit answer invalid.
const (
	// AuditInvalidFinish: an L1 answer whose finish reason is not one of
	// AuditL1Rule.RequireFinish.
	AuditInvalidFinish = "finish_not_required"
	// AuditInvalidUsage: an L1 answer without positive input and output
	// counts (missing, or a relayed 0/0).
	AuditInvalidUsage = "usage_missing"
)

const (
	// retryBaseSeconds and retryJitterSeconds: a retried request is due
	// 30·2^attempt s plus up to 60 s after its failure (dr §6.6).
	retryBaseSeconds   = 30
	retryJitterSeconds = 60
	// l1RoundGraceSeconds extends an L1 round's window for its retries.
	l1RoundGraceSeconds = 600
	// rateLimitPauseCount 429 answers within rateLimitPauseWindow seconds
	// pause the run for rateLimitPauseSeconds.
	rateLimitPauseCount   = 10
	rateLimitPauseWindow  = 300
	rateLimitPauseSeconds = 300
)

// AuditRequestSpec is what every request of one side of a run shares (dr
// §7.0): the protocol (the L1 protocol apart), the model name, the
// baseline's audit parameters and output limits.
type AuditRequestSpec struct {
	// Protocol is AuditProtocol(baseline, target override); L1Protocol is the
	// baseline's protocol, which L1 always uses.
	Protocol, L1Protocol Protocol
	// Model is the target's public name on the e2e path, the reference's
	// request model on the reference side.
	Model  string
	Params ParamsProfile
	Limits OutputLimits
}

// AuditedSpec is the spec of a run's audited side: the public name, in the
// baseline's audit parameters (never the current reference row's).
func AuditedSpec(baseline BaselineData, target *model.FpAuditTarget) AuditRequestSpec {
	return AuditRequestSpec{
		Protocol:   AuditProtocol(baseline, Protocol(target.AuditProtocol)),
		L1Protocol: baseline.Protocol,
		Model:      target.PublicName,
		Params:     cloneParams(baseline.Profile.Audit),
		Limits:     baseline.Profile.Limits,
	}
}

// ReferenceSpec is the spec of a run's reference side: the baseline's
// protocol, the reference's request model and the baseline's parameters.
func ReferenceSpec(baseline BaselineData) AuditRequestSpec {
	return AuditRequestSpec{
		Protocol:   baseline.Protocol,
		L1Protocol: baseline.Protocol,
		Model:      baseline.Profile.RequestModel(baseline.ModelKey),
		Params:     cloneParams(baseline.Profile.Audit),
		Limits:     baseline.Profile.Limits,
	}
}

// KBFProbeText is the prompt of a KBF bank item: its committed question
// with the answer instruction, the text registration sent.
func KBFProbeText(item KBFBankItem) string {
	return probe.KBFPrompt(item.Question)
}

// LineupMessages is the history of a LINEUP turn: U1, A1, …, U(t-1), A(t-1),
// then Ut, all from the committed session; identical for both sides.
func LineupMessages(s LineupSession, turn int) ([]ProbeMessage, error) {
	if turn < 2 || turn > len(s.Turns) {
		return nil, fmt.Errorf("fingerprint: LINEUP session %s has no turn %d to ask", s.ID, turn)
	}
	messages := make([]ProbeMessage, 0, 2*turn-1)
	for i := range turn - 1 {
		messages = append(messages, ProbeMessage{Role: RoleUser, Content: s.Turns[i].User},
			ProbeMessage{Role: RoleAssistant, Content: s.Turns[i].Assistant})
	}
	return append(messages, ProbeMessage{Role: RoleUser, Content: s.Turns[turn-1].User}), nil
}

// renderProbe is the one rendering seam of probe disguise (decision 2,
// decided: not now): the messages and output limit of one probe item in the
// suite's rendering. The rendering is bare_v2, the bare forms of dr
// §7: an L1 string's text, a KBF item's prompt, an FC question's prompt, a
// LINEUP turn's history. Item is a probe.L1String, KBFBankItem,
// probe.FCQuestion or LineupPick with its LineupSession.
func renderProbe(layer string, item any, suite AuditSuite, limits OutputLimits) ([]ProbeMessage, int, error) {
	if suite.Rendering != "bare_v2" {
		return nil, 0, fmt.Errorf("fingerprint: probe rendering %q is not supported", suite.Rendering)
	}
	user := func(text string) []ProbeMessage { return []ProbeMessage{{Role: RoleUser, Content: text}} }
	switch typed := item.(type) {
	case probe.L1String:
		if layer == LayerL1 {
			return user(typed.Text), limits.FC, nil
		}
	case KBFBankItem:
		if layer == LayerKBF {
			return user(KBFProbeText(typed)), limits.KBF, nil
		}
	case probe.FCQuestion:
		if layer == LayerFC {
			return user(typed.Prompt), limits.FC, nil
		}
	case lineupItem:
		if layer == LayerLineup {
			messages, err := LineupMessages(typed.session, typed.turn)
			return messages, limits.Lineup, err
		}
	}
	return nil, 0, fmt.Errorf("fingerprint: no %s probe of type %T", layer, item)
}

// lineupItem is one LINEUP turn as renderProbe takes it.
type lineupItem struct {
	session LineupSession
	turn    int
}

// L1Request is the request of an L1 string: the string alone, no system
// prompt, the baseline protocol, the FC output limit, never streamed.
func L1Request(spec AuditRequestSpec, suite AuditSuite, s probe.L1String) (ProbeRequest, error) {
	messages, limit, err := renderProbe(LayerL1, s, suite, spec.Limits)
	if err != nil {
		return ProbeRequest{}, err
	}
	return ProbeRequest{Protocol: spec.L1Protocol, Model: spec.Model, Messages: messages, MaxTokens: limit, Params: cloneParams(spec.Params)}, nil
}

// KBFRequest is the request of a KBF item (one item per request).
func KBFRequest(spec AuditRequestSpec, suite AuditSuite, item KBFBankItem, stream bool) (ProbeRequest, error) {
	messages, limit, err := renderProbe(LayerKBF, item, suite, spec.Limits)
	if err != nil {
		return ProbeRequest{}, err
	}
	return ProbeRequest{Protocol: spec.Protocol, Model: spec.Model, Messages: messages, MaxTokens: limit, Params: cloneParams(spec.Params), Stream: stream}, nil
}

// FCRequest is one fresh single-turn request of an FC question.
func FCRequest(spec AuditRequestSpec, suite AuditSuite, q probe.FCQuestion, stream bool) (ProbeRequest, error) {
	messages, limit, err := renderProbe(LayerFC, q, suite, spec.Limits)
	if err != nil {
		return ProbeRequest{}, err
	}
	return ProbeRequest{Protocol: spec.Protocol, Model: spec.Model, Messages: messages, MaxTokens: limit, Params: cloneParams(spec.Params), Stream: stream}, nil
}

// LineupRequest is the request of a LINEUP turn on one side: the audited
// request with the planned stream flag, or a reference call (never
// streamed) with the reference spec.
func LineupRequest(spec AuditRequestSpec, suite AuditSuite, s LineupSession, turn int, stream bool) (ProbeRequest, error) {
	messages, limit, err := renderProbe(LayerLineup, lineupItem{session: s, turn: turn}, suite, spec.Limits)
	if err != nil {
		return ProbeRequest{}, err
	}
	return ProbeRequest{Protocol: spec.Protocol, Model: spec.Model, Messages: messages, MaxTokens: limit, Params: cloneParams(spec.Params), Stream: stream}, nil
}

// L0MintRequest is a mint of the audit's signature check: the
// vendor-native Responses request of the signature probe to the audited
// model at effort, with a fresh nonce in the text so that a cached item of
// another run never verifies.
func L0MintRequest(spec AuditRequestSpec, effort, nonce string) ProbeRequest {
	req := l0ProbeRequest(spec.Model, l0ProbeText+" Reference "+nonce+".", effort, nil)
	req.MaxTokens = l0MintMaxTokens
	return req
}

// L0Applies reports whether an audit runs the signature check against the
// baseline: its vendor and source type are among the method's (phase 2:
// OpenAI with an official reference). Otherwise the layer is skipped
// vendor_unsupported and raises no flag.
func L0Applies(rule AuditL0Rule, baseline BaselineData) bool {
	return slices.Contains(rule.Vendors, baseline.Vendor) && slices.Contains(rule.SourceTypes, baseline.SourceType)
}

// L0Outcome is how an L0 verdict counts under the layer's mode (dr §7.5):
// in hard mode judge.L0HardEvidence of failed and mismatch, in flag_only
// mode the flags l0_failed (detail: the reason) and l0_mismatch instead;
// in both modes unavailable, signature_missing and signature_dropped raise
// signature_unavailable, and request_modified neither flags nor counts.
func L0Outcome(verdict probe.L0Verdict, reason, mode string) (hard, flag, detail string) {
	switch verdict {
	case probe.L0Failed, probe.L0Mismatch:
		if mode == AuditModeHard {
			return judge.L0HardEvidence(verdict), "", ""
		}
		if verdict == probe.L0Failed {
			return "", "l0_failed", reason
		}
		return "", "l0_mismatch", reason
	case probe.L0Unavailable, probe.L0SignatureMissing, probe.L0SignatureDropped:
		return "", "signature_unavailable", string(verdict)
	}
	return "", "", ""
}

// AuditAnswer is how one answer of an audit counts.
type AuditAnswer struct {
	// Text is the trimmed answer text of a valid answer.
	Text string
	// Invalid is "" for a valid answer, else the AnswerText reason or an
	// AuditInvalid* or parse reason.
	Invalid string
	// Retry: the invalid answer is retried like a request error (L1 only).
	Retry bool
	// Number and Match are a valid KBF answer's value and whether it matches
	// the item's reference.
	Number probe.ParsedNumber
	Match  bool
	// Category is a valid FC answer's category.
	Category string
}

// ReadL1Answer reads an L1 answer (dr §7.1): valid iff AnswerText is
// valid, the finish reason is one of rule.RequireFinish, and the usage has
// positive input and output counts. A relayed 0/0 is cleared by
// NormalizeRelayedUsage before this, so it is invalid too. Invalid samples
// are retried inside the round's window.
func ReadL1Answer(resp ProbeResponse, err error, rule AuditL1Rule) AuditAnswer {
	text, invalid := AnswerText(resp, err)
	switch {
	case invalid != "":
	case !slices.Contains(rule.RequireFinish, resp.FinishReason):
		invalid = AuditInvalidFinish
	case resp.Usage.Input == nil || *resp.Usage.Input <= 0 || resp.Usage.Output == nil || *resp.Usage.Output <= 0:
		invalid = AuditInvalidUsage
	}
	if invalid != "" {
		return AuditAnswer{Invalid: invalid, Retry: true}
	}
	return AuditAnswer{Text: text}
}

// ReadKBFAnswer reads a KBF answer (dr §7.2): valid iff AnswerText is
// valid and the text parses strictly in the item's committed domain. An
// answer that does not parse is final, never retried.
func ReadKBFAnswer(resp ProbeResponse, err error, item KBFBankItem) AuditAnswer {
	text, invalid := AnswerText(resp, err)
	if invalid != "" {
		return AuditAnswer{Invalid: invalid}
	}
	parsed := probe.ParseNumericAnswer(text, item.AnswerDomain())
	if !parsed.Valid {
		return AuditAnswer{Invalid: parsed.Reason, Number: parsed}
	}
	return AuditAnswer{Text: text, Number: parsed, Match: item.Rule.Match(parsed.Value, item.Ref)}
}

// ReadFCAnswer reads an FC answer (dr §7.3): valid iff AnswerText is valid
// (an empty answer is invalid, never the other category); its category is
// that of its normalized text.
func ReadFCAnswer(resp ProbeResponse, err error, q probe.FCQuestion) AuditAnswer {
	text, invalid := AnswerText(resp, err)
	if invalid != "" {
		return AuditAnswer{Invalid: invalid}
	}
	return AuditAnswer{Text: text, Category: q.Categorize(probe.NormalizeFCAnswer(text))}
}

// ReadLineupAnswer reads one reply of a LINEUP turn: valid iff AnswerText
// is valid. An empty or cut audited reply makes the turn invalid, never
// "dissimilar".
func ReadLineupAnswer(resp ProbeResponse, err error) AuditAnswer {
	text, invalid := AnswerText(resp, err)
	return AuditAnswer{Text: text, Invalid: invalid}
}

// UsageStateOf is the usage state of a request's outcome (dr §7.0):
// none without a response, zeroed for a relayed 0/0 turned missing,
// missing without counts, reported otherwise.
func UsageStateOf(resp ProbeResponse, err error) string {
	switch {
	case resp.Status == 0 && err != nil:
		return model.FpUsageNone
	case resp.UsageZeroed:
		return model.FpUsageZeroed
	case resp.Usage.Input == nil && resp.Usage.Output == nil:
		return model.FpUsageMissing
	}
	return model.FpUsageReported
}

// SlotAction is what the tick does with a slot after an attempt.
type SlotAction string

const (
	// SlotRecord: an answer came back; the layer reads it (it may still be
	// invalid).
	SlotRecord SlotAction = "record"
	// SlotRetry: back to planned, due at SlotOutcome.DueAt.
	SlotRetry SlotAction = "retry"
	// SlotFail: failed with no retry; an invalid observation.
	SlotFail SlotAction = "fail"
	// SlotStop: the run stops with SlotOutcome.Stop.
	SlotStop SlotAction = "stop"
)

// SlotOutcome is the tick's decision about one attempt of a slot.
type SlotOutcome struct {
	Action SlotAction
	Class  FailureClass
	// DueAt is when a retried slot is due again.
	DueAt int64
	// Stop is the run's stop reason and Notice the root notice kind of a
	// stop.
	Stop, Notice string
}

// ClassifySlotOutcome decides what follows an attempt of a slot whose
// outcome classified as class (dr §6.6). attempts is the attempts made so
// far (1 after the first send), deadline the slot's layer deadline
// (SlotDeadline) and jitter a value in [0, 60] from the tick's random
// source. Transport errors, 5xx answers and incomplete answers are retried
// while attempts remain, at now + 30·2^attempts + jitter seconds clipped to
// the deadline, and so are 429 answers; past the deadline or out of
// attempts they fail. Relayed 4xx answers and error envelopes fail with no
// retry. Account, origin and model failures stop the run.
func ClassifySlotOutcome(class FailureClass, status, attempts, maxAttempts int, now, deadline, jitter int64) SlotOutcome {
	out := SlotOutcome{Class: class}
	retry := func() SlotOutcome {
		due := now + int64(retryBaseSeconds)<<min(max(attempts, 0), 20) + min(max(jitter, 0), retryJitterSeconds)
		if attempts >= maxAttempts || now >= deadline {
			out.Action = SlotFail
			return out
		}
		out.Action, out.DueAt = SlotRetry, min(due, deadline)
		return out
	}
	stop := func(reason, notice string) SlotOutcome {
		out.Action, out.Stop, out.Notice = SlotStop, reason, notice
		return out
	}
	switch class {
	case FailureNone:
		out.Action = SlotRecord
		return out
	case FailureTransport, FailureIncomplete, FailureRateLimited:
		return retry()
	case FailureUpstream:
		if status >= 500 {
			return retry()
		}
		out.Action = SlotFail
		return out
	case FailureUnauthorized:
		return stop(AuditStopAccountUnauthorized, NoticeAuditAccountUnauthorized)
	case FailureUnfunded:
		return stop(AuditStopAccountUnfunded, NoticeAuditAccountUnfunded)
	case FailureRedirect:
		return stop(AuditStopOriginRedirect, NoticeE2EOriginRedirect)
	case FailureNetworkRefused:
		return stop(AuditStopNetworkRefused, NoticeE2ENetworkRefused)
	case FailureForbidden:
		return stop(AuditStopStopped, NoticeAuditStopped)
	case FailureModelUnavailable:
		return stop(AuditStopModelUnavailable, NoticeModelUnavailable)
	}
	out.Action = SlotFail
	return out
}

// RetryInvalidAnswer is the decision about an L1 answer that came back
// invalid: retried like a request error inside the round's window, else a
// failed sample.
func RetryInvalidAnswer(attempts, maxAttempts int, now, deadline, jitter int64) SlotOutcome {
	out := ClassifySlotOutcome(FailureTransport, 0, attempts, maxAttempts, now, deadline, jitter)
	out.Class = FailureNone
	return out
}

// SlotDeadline is the last time a slot may be retried (dr §6.6): an L1
// round's window end plus 10 minutes, a LINEUP turn's WindowSeconds after
// its first send (firstSent), every other slot the run's window end.
func SlotDeadline(row model.FpRunRequest, windowStart, windowEnd int64, suite AuditSuite, firstSent int64) int64 {
	switch row.Layer {
	case LayerL1:
		if row.Round >= 1 && row.Round <= len(suite.Schedule.L1Placement) {
			w := float64(windowEnd - windowStart)
			end := windowStart + int64(math.Ceil(w*suite.Schedule.L1Placement[row.Round-1][1]))
			return end + l1RoundGraceSeconds
		}
	case LayerLineup:
		if firstSent > 0 {
			return firstSent + int64(suite.Lineup.WindowSeconds)
		}
	}
	return windowEnd
}

// RateLimitPause is when a run paused by 429 answers may send again: the
// rateLimitPauseCount-th most recent 429 at or after now − 5 minutes pauses
// it for 5 minutes from now; 0 when it is not paused. times are the run's
// 429 times.
func RateLimitPause(times []int64, now int64) int64 {
	recent := 0
	for _, t := range times {
		if t > now-rateLimitPauseWindow && t <= now {
			recent++
		}
	}
	if recent >= rateLimitPauseCount {
		return now + rateLimitPauseSeconds
	}
	return 0
}

// StopDetail is what the notice of a run stop says beyond the run.
type StopDetail struct {
	// Account is the audit account id, Origin the run's target URL or host
	// and Group its audit group.
	Account int64
	Origin  string
	Group   string
	// Reason is what stopped an audit_stopped run: the failure class
	// (account_forbidden when empty) or the group check that failed.
	Reason string
	// Field is the code of the user or token field of a tampered account
	// that differs.
	Field string
	// Reference is the reference whose channel is in another group, for a
	// reference_group_leak stop; 0 when the leak is the audit group's.
	Reference int64
}

// RunStopNotice is the root notice of a run stop (dr §6.6): its kind, its
// subject and params in the forms of the notice table. ok is false for a
// stop without a notice (cancelled, budget_exhausted, internal_error,
// interrupted).
func RunStopNotice(stop string, run *model.FpRun, d StopDetail) (kind, subject string, params map[string]any, ok bool) {
	host := d.Origin
	if u, err := url.Parse(d.Origin); err == nil && u.Host != "" {
		host = u.Hostname()
	}
	account := "account:" + strconv.FormatInt(d.Account, 10)
	switch stop {
	case AuditStopAccountUnauthorized, AuditStopAccountUnfunded, AuditStopAccountKeyUnreadable:
		return stop, account, map[string]any{"Id": d.Account}, true
	case AuditStopAccountTampered:
		return NoticeAuditAccountTampered, account, map[string]any{"Id": d.Account, "Field": d.Field}, true
	case AuditStopReferenceGroupLeak:
		if d.Reference > 0 {
			return NoticeReferenceGroupLeak, "reference:" + strconv.FormatInt(d.Reference, 10), map[string]any{"Reference": d.Reference, "Run": run.Id}, true
		}
		return NoticeReferenceGroupLeak, "group:" + d.Group, map[string]any{"Group": d.Group, "Run": run.Id}, true
	case AuditStopOriginRedirect, AuditStopNetworkRefused:
		return stop, "origin:" + host, map[string]any{"Host": host}, true
	case AuditStopStopped:
		reason := d.Reason
		if reason == "" {
			reason = string(FailureForbidden)
		}
		return NoticeAuditStopped, "model:" + run.ModelKey, map[string]any{"Model": run.ModelKey, "Run": run.Id, "Reason": reason}, true
	case AuditStopModelUnavailable:
		return NoticeModelUnavailable, "model:" + run.ModelKey, map[string]any{"Model": run.ModelKey, "Group": d.Group}, true
	}
	return "", "", nil, false
}

// UsageSample is one answer as the usage consistency rule reads it.
type UsageSample struct {
	Valid      bool
	UsageState string
	Usage      ProbeUsage
	Text       string
}

// UsageConsistency is the outcome of the usage_inconsistent rule of a run.
type UsageConsistency struct {
	// Off: the rule did not run (no token framing for the baseline); Note
	// then says why.
	Off  bool
	Note string
	// Eligible and Mismatched count the answers the rule read and those
	// whose output count disagrees with the text.
	Eligible, Mismatched int
	// Raised: the flag is raised.
	Raised bool
}

// CheckUsageConsistency applies the usage_inconsistent rule (dr §7.6) to
// the answers of a run. framed reports whether the baseline has a token
// framing (DeriveL1Framing succeeded); count is the exact local count of a
// text (tokenkit.CountExact for the reference's tokenizer), its second
// result false for an inexact count. An answer is eligible when it is valid,
// its usage is reported with an output count, it is not 0/0, its text
// counts exactly, and its reasoning tokens are reported or the baseline
// shows the model does not reason on these requests (then they count as
// 0). An eligible answer mismatches when |output − reasoning − n| >
// OutputTolTokens; the flag is raised with at least MinAnswers eligible
// answers and a mismatch share of at least OutputMismatchRate.
func CheckUsageConsistency(samples []UsageSample, framed bool, count func(text string) (int, bool), reasoning L3TokenStats, rule AuditPurityRule) UsageConsistency {
	if !framed || count == nil {
		return UsageConsistency{Off: true, Note: "usage_inconsistent_off: framing"}
	}
	nonReasoning := reasoning.ReasoningNonzero == 0 && reasoning.Samples >= rule.MinAnswers
	var out UsageConsistency
	for _, s := range samples {
		u := s.Usage
		if !s.Valid || s.UsageState != model.FpUsageReported || u.Output == nil {
			continue
		}
		if u.Input != nil && *u.Input == 0 && *u.Output == 0 {
			continue
		}
		reasoningTokens := 0
		switch {
		case u.Reasoning != nil:
			reasoningTokens = *u.Reasoning
		case !nonReasoning:
			continue
		}
		n, exact := count(s.Text)
		if !exact {
			continue
		}
		out.Eligible++
		if abs(*u.Output-reasoningTokens-n) > rule.OutputTolTokens {
			out.Mismatched++
		}
	}
	out.Raised = out.Eligible >= max(rule.MinAnswers, 1) &&
		float64(out.Mismatched) >= rule.OutputMismatchRate*float64(out.Eligible)
	return out
}

// abs is |v|.
func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
