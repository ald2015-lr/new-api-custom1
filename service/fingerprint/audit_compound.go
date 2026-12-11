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
	"math"
	"net/http"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/probe"
)

// The compound slots of an audit (dr §6.6, §7.4, §7.5): a LINEUP turn and
// the L0 check. Their planned row is the first audited request; every
// further call inserts its child row as sent before it is made, is retried
// in place and is charged at its own side's price.

// Probe ids of the child rows of an audit's L0 check and of its result.
const (
	l0ProbeMint         = "mint"
	l0ProbeCountWith    = "count_with"
	l0ProbeCountWithout = "count_without"
	l0ProbeReplay       = "replay"
	l0ProbeCheck        = "check"
	// lineupProbeReference is the probe id of a LINEUP reference call.
	lineupProbeReference = "reference"
)

// Reasons a LINEUP turn or an L0 check has no conclusion beyond the
// answers' own invalid reasons.
const (
	// compoundReasonBudget: the reference side's budget refused a call.
	compoundReasonBudget = "budget"
	// compoundReasonInternal: a call could not be written or panicked.
	compoundReasonInternal = "internal"
	// lineupReasonReference prefixes the reason of a reference reply that
	// stayed invalid.
	lineupReasonReference = "reference_"
	// lineupReasonScore: the scores gave no rank variable.
	lineupReasonScore = "score"
)

// refCallResult is the outcome of one reference call of a compound slot.
type refCallResult struct {
	resp ProbeResponse
	err  error
	text string
	// invalid is "" for a usable answer, else why the call has none.
	invalid string
	// started is when the call was first sent.
	started int64
}

// refReader decides about a reference answer: invalid is "" for a usable
// answer; retryOnce asks for one more attempt of an answered but unusable
// reply (an empty or cut LINEUP reply).
type refReader func(resp ProbeResponse, err error) (text, invalid string, retryOnce bool)

// lineupReferenceReader reads a LINEUP reference reply: usable when
// AnswerText is valid; an empty or cut reply is retried once (the
// reference is the honest source, dr §7.4).
func lineupReferenceReader(resp ProbeResponse, err error) (string, string, bool) {
	text, invalid := AnswerText(resp, err)
	retry := invalid == AnswerInvalidEmpty || invalid == AnswerInvalidFinishLength
	return text, invalid, retry
}

// l0ReplayReader reads the paid L0 replay: only its status matters, the
// answer is cut by design (it reads input_transformations).
func l0ReplayReader(resp ProbeResponse, err error) (string, string, bool) {
	if err == nil && resp.Status/100 == 2 {
		return "", "", false
	}
	_, invalid := AnswerText(resp, err)
	return "", invalid, false
}

// referenceRetryable reports whether a reference call's request error is
// worth another attempt: no answer, a 429 or a 5xx.
func referenceRetryable(resp ProbeResponse, err error) bool {
	return resp.Status == 0 || resp.Status == http.StatusTooManyRequests || resp.Status >= 500 ||
		errors.Is(err, ErrIncompleteResponse)
}

// isStopped reports whether the run was stopped or cancelled.
func (rc *auditRunCtx) isStopped() bool {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return rc.stopped || rc.cancelled
}

// referenceCall makes one call of a compound slot to the baseline's
// reference with its child row (slot_role reference, sequence seq under
// parent): the row is inserted sent with the reference side's budget guard
// before the first attempt, retried in place while attempts remain and
// before deadline, and charged by ReferenceChargeOf. A budget refusal
// never stops the run: the call reports compoundReasonBudget.
func (rc *auditRunCtx) referenceCall(parent model.FpRunRequest, seq int, probeID string, req ProbeRequest, deadline int64, read refReader) refCallResult {
	t := rc.tick
	exec, err := rc.reference()
	if err != nil {
		return refCallResult{invalid: AuditSkipReferenceUnavailable}
	}
	now := t.now()
	child := &model.FpRunRequest{RunId: rc.run.Id, ParentSeq: parent.Seq, Seq: seq, Layer: parent.Layer, SlotRole: model.FpSlotRoleReference,
		ProbeId: probeID, Round: parent.Round, SampleIdx: parent.SampleIdx, DueAt: now, CreatedAt: now}
	worst := worstAmount(req, rc.price)
	claimed, err := rc.claimChild(child, BudgetSideReference, worst, true)
	switch {
	case err != nil:
		t.fail(err)
		return refCallResult{invalid: compoundReasonInternal}
	case !claimed:
		return refCallResult{invalid: compoundReasonBudget}
	}
	result := refCallResult{started: now}
	retriedOnce := false
	maxAttempts := max(rc.suite.Schedule.MaxAttempts, 1)
	for attempt := 1; ; attempt++ {
		resp, sendErr := rc.sendReference(exec, req)
		now := t.now()
		text, invalid, retryOnce := read(resp, sendErr)
		charge := ReferenceChargeOf(req, resp, sendErr, rc.price)
		class := invalid
		if c := ClassifyE2EFailure(resp, sendErr); invalid != "" && c != FailureNone {
			class = string(c)
		}
		fields := map[string]any{"http_status": resp.Status, "usage_state": UsageStateOf(resp, sendErr), "failure_class": class}
		answered := resp.Status != 0 && sendErr == nil
		retry := false
		switch {
		case invalid == "":
		case !answered || referenceRetryable(resp, sendErr):
			retry = attempt < maxAttempts && now < deadline
		case retryOnce && !retriedOnce:
			retry, retriedOnce = now < deadline, true
		}
		due := now
		switch {
		case retry:
			out := ClassifySlotOutcome(FailureTransport, 0, attempt, maxAttempts+1, now, deadline, t.jitter(retryJitterSeconds))
			due = max(out.DueAt, now)
			fields["status"], fields["due_at"] = model.FpRunRequestStatusPlanned, due
		case answered:
			fields["status"], fields["done_at"] = model.FpRunRequestStatusAnswered, now
		default:
			fields["status"], fields["done_at"] = model.FpRunRequestStatusFailed, now
		}
		if _, err := rc.complete(child.Id, attempt, BudgetSideReference, charge, rc.run.Kind == model.FpRunKindDrift, fields, nil, nil); err != nil {
			t.fail(err)
			return refCallResult{invalid: compoundReasonInternal, started: result.started}
		}
		result.resp, result.err, result.text, result.invalid = resp, sendErr, text, invalid
		if !retry {
			return result
		}
		// A retry that will not be made fails the child, so the run does not
		// wait for it.
		if rc.isStopped() {
			t.fail(rc.abandonChild(child.Id, attempt, string(failureInterrupted)))
			return result
		}
		if err := auditSleep(t.ctx, time.Duration(due-t.now())*time.Second); err != nil {
			t.fail(rc.abandonChild(child.Id, attempt, string(failureInterrupted)))
			return result
		}
		claimed, err := rc.claim(child.Id, attempt+1, BudgetSideReference, worst, true)
		switch {
		case err != nil:
			t.fail(err)
			return result
		case !claimed:
			t.fail(rc.abandonChild(child.Id, attempt, compoundReasonBudget))
			result.invalid = compoundReasonBudget
			return result
		}
	}
}

// sendReference makes one attempt on the reference executor, inside the
// reference concurrency limit (a drift run's slots already hold it).
func (rc *auditRunCtx) sendReference(exec ProbeExecutor, req ProbeRequest) (ProbeResponse, error) {
	if rc.run.Kind != model.FpRunKindDrift {
		select {
		case rc.tick.refSem <- struct{}{}:
			defer func() { <-rc.tick.refSem }()
		case <-rc.tick.ctx.Done():
			return ProbeResponse{}, rc.tick.ctx.Err()
		}
	}
	return rc.send(exec, req)
}

// countCall counts req's input tokens on the reference's free counting
// endpoint with its child row (charged nothing): n is the count, upstream
// the reference's rejection; ok is false when no count came back.
func (rc *auditRunCtx) countCall(parent model.FpRunRequest, seq int, probeID string, req ProbeRequest) (n int, upstream *UpstreamError, ok bool) {
	t := rc.tick
	exec, err := rc.reference()
	if err != nil {
		return 0, nil, false
	}
	counter, isCounter := exec.(TokenCounter)
	if !isCounter {
		return 0, nil, false
	}
	now := t.now()
	child := &model.FpRunRequest{RunId: rc.run.Id, ParentSeq: parent.Seq, Seq: seq, Layer: parent.Layer, SlotRole: model.FpSlotRoleReference,
		ProbeId: probeID, DueAt: now, CreatedAt: now}
	claimed, err := rc.claimChild(child, BudgetSideReference, Amount{}, true)
	if err != nil || !claimed {
		t.fail(err)
		return 0, nil, false
	}
	maxAttempts := max(rc.suite.Schedule.MaxAttempts, 1)
	for attempt := 1; ; attempt++ {
		ctx, cancel := context.WithTimeout(t.ctx, rc.requestTimeout())
		n, err = counter.CountInputTokens(ctx, req)
		cancel()
		now := t.now()
		status, class := http.StatusOK, ""
		var rejected *UpstreamError
		retry := false
		switch {
		case err == nil:
		case errors.As(err, &rejected):
			status, class = rejected.Status, string(FailureUpstream)
			retry = (status == http.StatusTooManyRequests || status >= 500) && attempt < maxAttempts
		default:
			status, class = 0, string(FailureTransport)
			retry = attempt < maxAttempts && !errors.Is(err, ErrCountUnsupported)
		}
		fields := map[string]any{"http_status": status, "failure_class": class, "usage_state": model.FpUsageNone}
		switch {
		case retry:
			fields["status"], fields["due_at"] = model.FpRunRequestStatusPlanned, now
		case err == nil || rejected != nil:
			fields["status"], fields["done_at"] = model.FpRunRequestStatusAnswered, now
		default:
			fields["status"], fields["done_at"] = model.FpRunRequestStatusFailed, now
		}
		if _, cerr := rc.complete(child.Id, attempt, BudgetSideReference, RequestCharge{PriceBasis: rc.price.Basis}, false, fields, nil, nil); cerr != nil {
			t.fail(cerr)
			return 0, nil, false
		}
		if retry && rc.isStopped() {
			t.fail(rc.abandonChild(child.Id, attempt, string(failureInterrupted)))
		}
		if !retry || rc.isStopped() {
			if err == nil {
				return n, nil, true
			}
			return 0, rejected, rejected != nil
		}
		claimed, cerr := rc.claim(child.Id, attempt+1, BudgetSideReference, Amount{}, true)
		switch {
		case cerr != nil:
			t.fail(cerr)
			return 0, nil, false
		case !claimed:
			t.fail(rc.abandonChild(child.Id, attempt, compoundReasonBudget))
			return 0, nil, false
		}
	}
}

// lineupTurnEdit stores a LINEUP turn in the record, replacing an earlier
// one of the same slot.
func lineupTurnEdit(turn AuditLineupTurn) func(*AuditRecord) {
	return func(r *AuditRecord) {
		if r.Lineup == nil {
			r.Lineup = &AuditLineup{Evidence: r.Modes.Lineup, Turns: []AuditLineupTurn{}}
		}
		r.Lineup.Turns = slices.DeleteFunc(r.Lineup.Turns, func(t AuditLineupTurn) bool { return t.Seq == turn.Seq })
		r.Lineup.Turns = append(r.Lineup.Turns, turn)
		slices.SortFunc(r.Lineup.Turns, func(a, b AuditLineupTurn) int { return a.Seq - b.Seq })
	}
}

// dispatchLineup runs one LINEUP turn (dr §7.4): the audited request is the
// planned row, retried within the turn's window; a valid audited reply is
// followed by the reference calls, started together, each retried within
// the window. The turn is valid when all five replies are; its scores, rank
// variable u and the replies' hashes (never their texts) go to the record.
func (t *auditTick) dispatchLineup(rc *auditRunCtx, row model.FpRunRequest, state *slotState) {
	pick, err := ParseLineupProbeID(row.ProbeId)
	if err != nil {
		t.failSlot(rc, row, err)
		return
	}
	session, found := rc.sessions[pick.SessionID]
	req, err := rc.request(row)
	if err == nil && !found {
		err = errors.New("fingerprint: LINEUP session not in the run's batches")
	}
	if err != nil {
		t.failSlot(rc, row, err)
		return
	}
	attempt := row.Attempts + 1
	claimed, err := rc.claim(row.Id, attempt, rc.probeSide(), worstAmount(req, rc.price), false)
	if err != nil || !claimed {
		t.fail(err)
		return
	}
	state.claimed = attempt
	now := t.now()
	// The turn's window starts at its first send. It is known in memory
	// only: a retry in a later tick, after the context was rebuilt, falls
	// back to the run's window end as its deadline (SlotDeadline).
	rc.mu.Lock()
	first := rc.firstSent[row.Id]
	if first == 0 && row.Attempts == 0 {
		first = now
		rc.firstSent[row.Id] = now
	}
	rc.mu.Unlock()
	resp, sendErr := rc.send(rc.exec, req)
	now = t.now()
	class := ClassifyE2EFailure(resp, sendErr)
	charge := ChargeOf(req, resp, sendErr, rc.price)
	deadline := rc.slotDeadline(row, first)
	out := ClassifySlotOutcome(class, resp.Status, attempt, rc.suite.Schedule.MaxAttempts, now, deadline, t.jitter(retryJitterSeconds))
	turn := AuditLineupTurn{Seq: row.Seq, SessionID: pick.SessionID, Turn: pick.Turn, Scores: []float64{}, ReplySHA256: []string{}}
	answer := ReadLineupAnswer(resp, sendErr)
	var result *model.FpProbeResult
	var edit func(*AuditRecord)
	switch {
	case out.Action == SlotFail:
		turn.Reason = string(class)
		edit = lineupTurnEdit(turn)
	case out.Action == SlotRecord && answer.Invalid != "":
		turn.Reason = answer.Invalid
		r := rc.resultRow(row, resp)
		result, edit = &r, lineupTurnEdit(turn)
	}
	done, err := rc.complete(row.Id, attempt, rc.probeSide(), charge, true, outcomeFields(out, resp, sendErr, now, answer.Invalid), result, edit)
	state.claimed = 0
	if err != nil || !done {
		t.fail(err)
		return
	}
	rc.noteOutcome(out, resp.Status)
	if out.Action != SlotRecord {
		return
	}
	t.answered.Add(1)
	if answer.Invalid != "" {
		return
	}
	turn = rc.lineupReferences(row, session, pick, answer.Text, deadline, turn)
	r := rc.resultRow(row, resp)
	r.Valid = turn.Valid
	if turn.Valid {
		r.RankU = turn.U
	}
	if err := rc.attachResult(row.Id, r, lineupTurnEdit(turn)); err != nil {
		t.fail(err)
	}
}

// lineupReferences makes the reference calls of a turn whose audited reply
// is valid and scores the turn.
func (rc *auditRunCtx) lineupReferences(row model.FpRunRequest, session LineupSession, pick LineupPick, audited string, deadline int64, turn AuditLineupTurn) AuditLineupTurn {
	n := max(rc.def.Suite.Lineup.References, 1)
	refReq, err := LineupRequest(rc.refSpec, rc.suite, session, pick.Turn, false)
	if err != nil {
		rc.tick.fail(err)
		turn.Reason = compoundReasonInternal
		return turn
	}
	if _, err := rc.reference(); err != nil {
		turn.Reason = AuditSkipReferenceUnavailable
		return turn
	}
	results := make([]refCallResult, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			defer func() {
				if r := recover(); r != nil {
					common.SysError(common.LogText("fingerprint audit run %d slot %d panicked: %T\n%s", rc.run.Id, row.Seq, r, debug.Stack()))
					results[i] = refCallResult{invalid: compoundReasonInternal}
				}
			}()
			results[i] = rc.referenceCall(row, i+1, lineupProbeReference, refReq, deadline, lineupReferenceReader)
		})
	}
	wg.Wait()
	texts := []string{audited}
	// The spread of the reference calls' starts, over the calls that were
	// sent (a call refused by the budget never started).
	var earliest, latest int64
	for _, res := range results {
		if res.invalid != "" && turn.Reason == "" {
			turn.Reason = res.invalid
			if res.invalid != compoundReasonBudget && res.invalid != compoundReasonInternal && res.invalid != AuditSkipReferenceUnavailable {
				turn.Reason = lineupReasonReference + res.invalid
			}
		}
		texts = append(texts, res.text)
		if res.started <= 0 {
			continue
		}
		if earliest == 0 || res.started < earliest {
			earliest = res.started
		}
		latest = max(latest, res.started)
	}
	turn.RefSpreadS = float64(latest - earliest)
	if turn.Reason != "" {
		return turn
	}
	for _, text := range texts {
		sum := sha256.Sum256([]byte(text))
		turn.ReplySHA256 = append(turn.ReplySHA256, hex.EncodeToString(sum[:]))
	}
	turn.Scores = probe.LineupScores(texts)
	u := probe.LineupU(turn.Scores, 0, AuditStream(rc.seed, "lineup", row.Seq))
	if math.IsNaN(u) || u <= 0 || u > 1 {
		turn.Reason = lineupReasonScore
		return turn
	}
	turn.U, turn.Valid = u, true
	return turn
}

// dispatchL0 runs the L0 check (dr §7.5): mints on the audited path,
// escalating the effort until a signed reasoning item and a tool call come
// back (the first mint is the planned row, further ones audited child
// rows), then counts the replayed history with and without the item on the
// reference's free counting endpoint and, when both counts are equal, makes
// one short paid replay; probe.JudgeL0 gives the verdict.
func (t *auditTick) dispatchL0(rc *auditRunCtx, row model.FpRunRequest, state *slotState) {
	efforts := l0Efforts(rc.data.Profile.Audit.ReasoningEffort)
	nonce := NewProbeItemID()
	check := BaselineL0{Ran: true}
	var minted l0Mint
	seq := 0
	for i, effort := range efforts {
		if i > 0 && rc.isStopped() {
			return
		}
		req := L0MintRequest(rc.spec, effort, nonce)
		worst := worstAmount(req, rc.price)
		id, attempt := row.Id, row.Attempts+1
		if i == 0 {
			claimed, err := rc.claim(row.Id, attempt, rc.probeSide(), worst, false)
			if err != nil || !claimed {
				t.fail(err)
				return
			}
			state.claimed = attempt
		} else {
			seq++
			now := t.now()
			child := &model.FpRunRequest{RunId: rc.run.Id, ParentSeq: row.Seq, Seq: seq, Layer: LayerL0, SlotRole: model.FpSlotRoleAudited,
				ProbeId: l0ProbeMint, SampleIdx: i, DueAt: now, CreatedAt: now}
			claimed, err := rc.claimChild(child, rc.probeSide(), worst, false)
			if err != nil || !claimed {
				t.fail(err)
				return
			}
			id, attempt = child.Id, 1
		}
		resp, sendErr := rc.send(rc.exec, req)
		now := t.now()
		class := ClassifyE2EFailure(resp, sendErr)
		maxAttempts := rc.suite.Schedule.MaxAttempts
		if i > 0 {
			// A further mint is not retried: the ladder goes on instead.
			maxAttempts = 1
		}
		out := ClassifySlotOutcome(class, resp.Status, attempt, maxAttempts, now, rc.slotDeadline(row, 0), t.jitter(retryJitterSeconds))
		done, err := rc.complete(id, attempt, rc.probeSide(), ChargeOf(req, resp, sendErr, rc.price), true, outcomeFields(out, resp, sendErr, now, ""), nil, nil)
		if i == 0 {
			state.claimed = 0
		}
		if err != nil || !done {
			t.fail(err)
			return
		}
		rc.noteOutcome(out, resp.Status)
		if out.Action != SlotRecord {
			if i == 0 || out.Action == SlotStop {
				// The planned mint is retried later, failed without an
				// answer (no check), or the run stopped.
				return
			}
			break
		}
		if i == 0 {
			t.answered.Add(1)
		}
		check.Attempts, check.Effort = i+1, effort
		if minted = l0MintedItems(resp); minted.ok() {
			break
		}
	}
	// The claimed model is the baseline's: a site name audited against a shared
	// baseline claims the real model it is compared with.
	obs := probe.L0Observation{Vendor: probe.L0VendorOpenAI, ClaimedModel: rc.data.ModelKey, HistoryVerified: true}
	if !minted.ok() {
		obs.SignatureMissing = true
	} else if reason := rc.l0Replay(row, &seq, check.Effort, nonce, minted, &obs); reason != "" {
		check.Ran, check.Verdict, check.Reason = false, "", reason
		edit := func(r *AuditRecord) {
			r.L0 = &AuditL0{Check: check, Reason: reason, Mode: r.Modes.L0}
			if reason == AuditSkipReferenceUnavailable || reason == compoundReasonBudget {
				if r.Skipped == nil {
					r.Skipped = map[string]string{}
				}
				r.Skipped[LayerL0] = reason
			}
		}
		result := model.FpProbeResult{Layer: LayerL0, Source: rc.source, ProbeId: l0ProbeCheck, RequestIdx: row.Seq, CreatedAt: t.now(),
			InputTokens: model.FpTokensMissing, OutputTokens: model.FpTokensMissing, CachedTokens: model.FpTokensMissing, ReasoningTokens: model.FpTokensMissing}
		if err := rc.attachResult(row.Id, result, edit); err != nil {
			t.fail(err)
		}
		return
	}
	verdict, reason := probe.JudgeL0(obs)
	check.Verdict, check.Reason = string(verdict), reason
	check.TokensWithBlock, check.TokensWithoutBlock, check.Transformations = obs.TokensWithBlock, obs.TokensWithoutBlock, obs.Transformations
	// The check is no answer of its own: its usage columns are missing, so
	// the usage, cache and reasoning flags never count it.
	result := model.FpProbeResult{Layer: LayerL0, Source: rc.source, ProbeId: l0ProbeCheck, RequestIdx: row.Seq, SignatureCheck: check.Verdict,
		Valid: slices.Contains([]probe.L0Verdict{probe.L0Verified, probe.L0Failed, probe.L0Mismatch}, verdict), CreatedAt: t.now(),
		InputTokens: model.FpTokensMissing, OutputTokens: model.FpTokensMissing, CachedTokens: model.FpTokensMissing, ReasoningTokens: model.FpTokensMissing}
	edit := func(r *AuditRecord) {
		r.L0 = &AuditL0{Check: check, Verdict: check.Verdict, Reason: reason, Mode: r.Modes.L0}
	}
	if err := rc.attachResult(row.Id, result, edit); err != nil {
		t.fail(err)
	}
}

// l0Replay counts the replayed history with and without the minted
// reasoning item and, when both counts are equal, replays it once, filling
// obs. It returns a reason when the replay could not run (the reference is
// unavailable, its budget refused, or the history cannot be built).
func (rc *auditRunCtx) l0Replay(row model.FpRunRequest, seq *int, effort, nonce string, minted l0Mint, obs *probe.L0Observation) string {
	if _, err := rc.reference(); err != nil {
		return AuditSkipReferenceUnavailable
	}
	with, without, err := minted.histories()
	if err != nil {
		rc.tick.fail(err)
		return compoundReasonInternal
	}
	reqWith := L0MintRequest(rc.refSpec, effort, nonce)
	reqWith.RawHistory = with
	reqWithout := L0MintRequest(rc.refSpec, effort, nonce)
	reqWithout.RawHistory = without
	*seq++
	n, rejected, ok := rc.countCall(row, *seq, l0ProbeCountWith, reqWith)
	switch {
	case ok && rejected == nil:
		obs.HTTPStatus, obs.TokensWithBlock = http.StatusOK, n
	case ok:
		// A rejected item, e.g. 400 invalid_encrypted_content.
		obs.HTTPStatus, obs.ErrorCode, obs.ErrorMessage = rejected.Status, rejected.Code, rejected.Message
	}
	*seq++
	if n, rejected, ok := rc.countCall(row, *seq, l0ProbeCountWithout, reqWithout); ok && rejected == nil {
		obs.TokensWithoutBlock = n
	}
	if obs.HTTPStatus != http.StatusOK || obs.TokensWithBlock <= 0 || obs.TokensWithBlock != obs.TokensWithoutBlock {
		return ""
	}
	replay := reqWith
	replay.MaxTokens = l0ReplayMaxTokens
	*seq++
	res := rc.referenceCall(row, *seq, l0ProbeReplay, replay, rc.record.WindowEnd, l0ReplayReader)
	switch res.invalid {
	case "":
		obs.Transformations = l0Transformations(res.resp.Body)
	case compoundReasonBudget, AuditSkipReferenceUnavailable:
		return res.invalid
	}
	return ""
}

// failSlot fails a planned slot whose request cannot be built: the run's
// stored items do not cover it. Nothing is sent or charged.
func (t *auditTick) failSlot(rc *auditRunCtx, row model.FpRunRequest, err error) {
	t.fail(err)
	attempt := row.Attempts + 1
	claimed, cerr := rc.claim(row.Id, attempt, rc.probeSide(), Amount{}, false)
	if cerr != nil || !claimed {
		t.fail(cerr)
		return
	}
	fields := map[string]any{"status": model.FpRunRequestStatusFailed, "failure_class": string(failureInternal), "done_at": t.now()}
	_, cerr = rc.complete(row.Id, attempt, rc.probeSide(), RequestCharge{}, false, fields, nil, nil)
	t.fail(cerr)
}
