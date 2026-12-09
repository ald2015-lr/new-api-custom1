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
	"maps"
	"math"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
)

// Every upstream request of a registration goes through registrationRun.call:
// it reserves the request's worst-case cost against the confirmed budget
// before sending, retries transient failures, and accounts the tokens and
// dollars the answer reports.

// registrationRetryDelays are the waits before the retries of a request that
// failed transiently: HTTP 408, 429 or 5xx, a transport error or timeout, or
// a cut or malformed 2xx body. After the last one the run stops (a resumed
// run starts the step again). Tests may shorten them.
var registrationRetryDelays = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}

// outputLimit names the output token limit of a ReferenceProfile a request
// is sent with.
type outputLimit int

const (
	limitFC outputLimit = iota + 1
	limitKBF
	limitGeneration
	limitLineup
)

// profileLimit is the output token limit of kind in p.
func profileLimit(p ReferenceProfile, kind outputLimit) int {
	switch kind {
	case limitKBF:
		return p.Limits.KBF
	case limitGeneration:
		return p.Limits.Generation
	case limitLineup:
		return p.Limits.Lineup
	}
	return p.Limits.FC
}

// referenceSource is one reference taking part in a registration: the
// registered model (the target) or one of its discriminators.
type referenceSource struct {
	// key names the source in probe results: "target" or "disc_<id>".
	key      string
	ref      *model.FpReference
	exec     ProbeExecutor
	protocol Protocol
	// own is the reference's own profile; answer is the profile it answers
	// probes with: own for the target, and for a discriminator the target's
	// audit parameters when both have the same vendor (SubstituteProfile).
	own    ReferenceProfile
	answer ReferenceProfile
	// substitutes is set when answer carries the target's parameters, so a
	// rejection of them can fall back to own.
	substitutes bool

	mu sync.Mutex
	// fallback: the discriminator rejected the target's parameters and
	// answers with its own profile for the rest of the run.
	fallback bool
	// answered holds the request kinds (probeCall.requestKind) the source
	// returned a 2xx answer to; rejections counts, per kind, the requests
	// rejected with a 4xx since the last 2xx answer of that kind.
	answered   map[string]bool
	rejections map[string]int
	// loggedStep is the step whose first rejected probe was logged.
	loggedStep string
}

// answeredKinds lists the kinds the source answered, sorted, for the
// sealed state of a run.
func (s *referenceSource) answeredKinds() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Sorted(maps.Keys(s.answered))
}

// probeCall is one request of a registration step.
type probeCall struct {
	src *referenceSource
	req ProbeRequest
	// kind is the output limit req.MaxTokens follows; 0 keeps the caller's
	// MaxTokens even when the profile changes.
	kind    outputLimit
	variant bool
	// ownProfile pins the source's own profile (L1 describes the reference
	// itself, L0 and L3 probe its own behaviour).
	ownProfile bool
	// substitute is set while req carries the target's parameters.
	substitute bool
	// count asks the free input-token counting endpoint instead of
	// generating.
	count bool
	// expectError marks a deliberately invalid request: any HTTP answer is
	// its result.
	expectError bool
	// rejectedKind is the kind of the call's first rejected attempt;
	// repeated and trial record the extra attempts the rejection policy
	// made (the same request once more, then the source's own profile).
	rejectedKind      string
	repeated, trial   bool
	trialRejectStatus int
}

// requestKind names what a request asks of its source: the protocol, the
// model, the parameters and the output limit, or the free count. A source
// that answers one kind may still refuse another (a variant effort, a
// generation output limit, the target's parameters, another protocol), so
// the rejection policy tracks first answers per kind.
func (c *probeCall) requestKind() string {
	if c.count {
		return "count"
	}
	p := c.req.Params
	temperature := "default"
	switch {
	case p.OmitTemperature:
		temperature = "omitted"
	case p.Temperature != nil:
		temperature = strconv.FormatFloat(*p.Temperature, 'g', -1, 64)
	}
	return strings.Join([]string{string(c.req.Protocol), c.req.Model, p.ReasoningEffort, p.Thinking, temperature,
		strconv.Itoa(c.req.MaxTokens)}, "|")
}

// newCall is a request of src with text as the only user message, the
// output limit kind and the Audit (or, with variant, the Variant)
// parameters of the profile src answers with. ownProfile forces the
// source's own profile.
func (s *referenceSource) newCall(text string, kind outputLimit, variant, ownProfile bool) probeCall {
	c := probeCall{src: s, kind: kind, variant: variant, ownProfile: ownProfile || !s.substitutes}
	c.req = ProbeRequest{Protocol: s.protocol, Messages: []ProbeMessage{{Role: RoleUser, Content: text}}}
	s.applyProfile(&c)
	return c
}

// applyProfile sets the model, parameters and output limit of c from the
// profile its source answers with now.
func (s *referenceSource) applyProfile(c *probeCall) {
	s.mu.Lock()
	substitute := !c.ownProfile && !s.fallback
	s.mu.Unlock()
	p := s.own
	if substitute {
		p = s.answer
	}
	params := p.Audit
	if c.variant {
		params = p.Variant
	}
	c.substitute = substitute
	c.req.Model = p.RequestModel(s.ref.ModelKey)
	c.req.Params = cloneParams(params)
	if c.kind != 0 {
		c.req.MaxTokens = profileLimit(p, c.kind)
	}
}

// markAnswered records a 2xx answer to a request of kind.
func (s *referenceSource) markAnswered(kind string) {
	s.mu.Lock()
	s.answered[kind] = true
	delete(s.rejections, kind)
	s.mu.Unlock()
}

// callOutcome is the result of one probeCall.
type callOutcome struct {
	resp ProbeResponse
	// count is the answer of a counting call.
	count int
	// err says why the call produced no usable answer although the run goes
	// on: an upstream error envelope, a rejected count or an over-long body.
	err error
}

// sendVerdict is what call does after one attempt.
type sendVerdict int

const (
	sendDone sendVerdict = iota
	sendRetry
	sendSwitched
	sendFatal
)

// Rejection policy limits: a source that rejects this many requests of a
// kind it never answered is misconfigured for that kind, and one that
// rejects this many requests of a kind in a row after answering it has
// stopped serving it; both stop the run.
const (
	maxRejectionsBeforeAnswer = 3
	maxConsecutiveRejections  = 10
)

// parameterErrorCodes are error codes that name a refused request
// parameter.
var parameterErrorCodes = []string{"unsupported_parameter", "unsupported_value", "invalid_parameter", "invalid_value"}

// budgetCeilingChunk is the share of the cap by which the spending ceiling
// written ahead to the run row grows at least.
const budgetCeilingChunk = 0.02

// registrationBudget enforces the confirmed spending cap. Every request
// reserves its worst-case cost before it is sent, so concurrent requests
// cannot together pass the cap; the reservation is replaced by the actual
// cost when the answer arrives. A request that does not fit while others
// are in flight waits for them to settle, and stops the run only when it
// would not fit even once they all have.
//
// The cap also holds across a crash. Before a reservation takes the run
// past ceiling, the ceiling is raised and written to the run row
// (fp_runs.cost_estimate, through persist) first, so the row always holds
// at least what the run may have spent, and a resumed run starts its budget
// from it. The ceiling grows by at least budgetCeilingChunk of the cap (and
// at least the request's worst case) to keep those writes rare; after a
// crash the resumed run may count up to that much it never spent. It also
// totals the running step.
type registrationBudget struct {
	mu       sync.Mutex
	maxUSD   float64
	spentUSD float64
	reserved float64
	ceiling  float64
	tokens   int64
	step     RegistrationStep
	// persist writes a raised ceiling to the run row; nil keeps it in
	// memory.
	persist func(usd float64) error
	// settled is closed and dropped by the next settle; reserve waits on it
	// while the reservations in flight leave no room.
	settled chan struct{}
}

func (b *registrationBudget) reserve(ctx context.Context, worst float64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for b.spentUSD+b.reserved+worst > b.maxUSD {
		if b.spentUSD+worst > b.maxUSD {
			// Settling only adds spending: the request can never fit.
			return common.NewMessage("The registration budget of {{max}} USD is exhausted",
				map[string]any{"max": strconv.FormatFloat(b.maxUSD, 'f', -1, 64)})
		}
		// Only requests in flight are in the way; one of them settles.
		if b.settled == nil {
			b.settled = make(chan struct{})
		}
		settled := b.settled
		b.mu.Unlock()
		select {
		case <-ctx.Done():
			b.mu.Lock()
			return ctx.Err()
		case <-settled:
		}
		b.mu.Lock()
	}
	if need := b.spentUSD + b.reserved + worst; need > b.ceiling {
		ceiling := min(b.maxUSD, max(need, b.ceiling+max(budgetCeilingChunk*b.maxUSD, worst)))
		if b.persist != nil {
			if err := b.persist(ceiling); err != nil {
				return err
			}
		}
		b.ceiling = ceiling
	}
	b.reserved += worst
	return nil
}

// settle replaces the reservation worst of one sent request by its cost.
func (b *registrationBudget) settle(worst, usd float64, input, output int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reserved = max(b.reserved-worst, 0)
	b.spentUSD += usd
	b.tokens += input + output
	b.step.Requests++
	b.step.InputTokens += input
	b.step.OutputTokens += output
	b.step.CostUSD += usd
	if b.settled != nil {
		close(b.settled)
		b.settled = nil
	}
}

// totals returns the money and tokens spent by the run so far, the
// reservations of requests in flight included.
func (b *registrationBudget) totals() (usd float64, tokens int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.spentUSD + b.reserved, b.tokens
}

// recorded is the spending a running run keeps in its row: the ceiling,
// or the spending when that is higher.
func (b *registrationBudget) recorded() float64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return max(b.ceiling, b.spentUSD+b.reserved)
}

// stepCost is the money spent by the running step so far.
func (b *registrationBudget) stepCost() float64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.step.CostUSD
}

// closeStep returns the totals of the running step as the record of step
// name and starts a new one.
func (b *registrationBudget) closeStep(name string, finishedAt int64) RegistrationStep {
	b.mu.Lock()
	defer b.mu.Unlock()
	record := b.step
	record.Name = name
	record.FinishedAt = finishedAt
	b.step = RegistrationStep{}
	return record
}

// tokenCostUSD prices tokens at a reference's per-million prices.
func tokenCostUSD(ref *model.FpReference, input, output int64) float64 {
	return (float64(input)*ref.PriceInputPerM + float64(output)*ref.PriceOutputPerM) / 1e6
}

// worstCaseUSD bounds the cost of req before it is sent (worstCaseTokens).
func worstCaseUSD(ref *model.FpReference, req ProbeRequest) float64 {
	input, output := worstCaseTokens(req)
	return tokenCostUSD(ref, input, output)
}

// answerCost is what a sent request cost. The reference's prices are the
// floor: the reported tokens at those prices, or without usage the worst
// case whenever the upstream may have generated: a 2xx or 5xx answer, or a
// request that got no answer after it was written (a dropped connection, a
// deadline, a cancelled run; a cancellation is charged even when the
// executor cannot tell whether the request was written). Nothing is
// charged for a rejection or a request that never left. A cost the router
// reported (usage.cost plus, for a request billed to the account's own
// provider key, the provider's upstream cost) counts when it is higher; it
// never lowers the charge, since usage.cost alone leaves out what the
// provider bills directly.
func answerCost(ref *model.FpReference, resp ProbeResponse, err error, worst float64) (usd float64, input, output int64) {
	if resp.Usage.Input != nil {
		input = int64(max(*resp.Usage.Input, 0))
	}
	if resp.Usage.Output != nil {
		output = int64(max(*resp.Usage.Output, 0))
	}
	switch {
	case resp.Usage.Input != nil || resp.Usage.Output != nil:
		usd = tokenCostUSD(ref, input, output)
	case resp.Status >= 200 && resp.Status < 300, resp.Status >= 500,
		resp.Status == 0 && (resp.RequestSent || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)):
		usd = worst
	}
	return max(usd, reportedCost(resp)), input, output
}

// reportedCost is the cost the router reported for resp: usage.cost plus,
// for a request billed to the account's own provider key, the provider's
// upstream cost; 0 when neither is reported.
func reportedCost(resp ProbeResponse) float64 {
	reported := 0.0
	for _, cost := range []*float64{resp.CostUSD, resp.UpstreamCostUSD} {
		if cost != nil && *cost >= 0 && !math.IsInf(*cost, 0) {
			reported += *cost
		}
	}
	return reported
}

// call sends c until it has an answer, retrying transient failures. A
// non-nil error stops the run: the context ended, the budget is exhausted,
// the source refused its configuration, or the retries ran out.
func (r *registrationRun) call(ctx context.Context, c probeCall) (callOutcome, error) {
	attempt := 0
	for {
		out, verdict, err := r.send(ctx, &c)
		switch verdict {
		case sendDone:
			return out, nil
		case sendFatal:
			return out, err
		case sendSwitched:
			continue
		}
		if attempt == len(registrationRetryDelays) {
			reason := "no answer"
			if out.err != nil {
				reason = reportedError(out.err).Error()
			}
			return out, common.NewMessage("Reference {{id}} did not answer after {{attempts}} attempts: {{error}}",
				map[string]any{"id": c.src.ref.Id, "attempts": attempt + 1, "error": reason})
		}
		timer := time.NewTimer(registrationRetryDelays[attempt])
		select {
		case <-ctx.Done():
			timer.Stop()
			return out, ctx.Err()
		case <-timer.C:
		}
		attempt++
	}
}

// send makes one attempt of c and classifies its answer.
func (r *registrationRun) send(ctx context.Context, c *probeCall) (callOutcome, sendVerdict, error) {
	if err := ctx.Err(); err != nil {
		return callOutcome{}, sendFatal, err
	}
	if c.count {
		return r.sendCount(ctx, c)
	}
	if c.substitute {
		// The source may have fallen back to its own profile since the call
		// was built.
		c.src.mu.Lock()
		stale := c.src.fallback
		c.src.mu.Unlock()
		if stale {
			c.src.applyProfile(c)
		}
	}
	worst := worstCaseUSD(c.src.ref, c.req)
	if err := r.budget.reserve(ctx, worst); err != nil {
		return callOutcome{}, sendFatal, err
	}
	reqCtx, cancel := context.WithTimeout(ctx, r.callTimeout(c))
	resp, err := c.src.exec.Do(reqCtx, c.req)
	cancel()
	usd, input, output := answerCost(c.src.ref, resp, err, worst)
	r.budget.settle(worst, usd, input, output)

	out := callOutcome{resp: resp, err: err}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return out, sendFatal, ctxErr
	}
	if err != nil {
		var message *common.Message
		switch {
		case errors.As(err, &message):
			// The executor refused the request itself (protocol, model name).
			return out, sendFatal, err
		case errors.Is(err, ErrResponseTooLarge):
			return out, sendDone, nil
		}
		return out, sendRetry, nil
	}
	status := resp.Status
	switch {
	case status == 408 || status == 429 || status >= 500:
		out.err = upstreamFailure(resp)
		return out, sendRetry, nil
	case status >= 200 && status < 300:
		c.src.markAnswered(c.requestKind())
		if c.trial {
			r.fallBack(c.src, c.trialRejectStatus)
		}
		return out, sendDone, nil
	case c.expectError:
		return out, sendDone, nil
	}
	out.err = upstreamFailure(resp)
	return r.rejected(c, out)
}

// rejected handles a 3xx or 4xx answer (other than 408 and 429). A
// rejection of authentication or the model, or a redirect, stops the run.
// Any other rejection may come from the source's configuration (a
// parameter or limit it refuses, which every request of that kind would
// meet) or from the one probe's content, so:
//
//   - a request of a kind the source never answered is sent once more,
//     unless the error names a parameter, so a passing glitch does not
//     count;
//   - a discriminator that still rejects the target's parameters, for a
//     kind it never answered with them, tries the probe with its own
//     profile, and answers with its own profile for the rest of the run
//     when that succeeds (fallBack);
//   - otherwise the probe is recorded as invalid (the first such rejection
//     of a step is logged with the source's detail), but
//     maxRejectionsBeforeAnswer such probes of a kind the source never
//     answered, or maxConsecutiveRejections in a row of any kind, stop the
//     run with the source's error.
func (r *registrationRun) rejected(c *probeCall, out callOutcome) (callOutcome, sendVerdict, error) {
	s := c.src
	status := out.resp.Status
	detail := upstreamDetail(reportedError(out.err))
	fatal := common.NewMessage("Reference {{id}} rejected the request with HTTP {{status}}: {{message}}",
		map[string]any{"id": s.ref.Id, "status": status, "message": detail})
	if status < 400 || status == 401 || status == 403 || status == 404 {
		return out, sendFatal, fatal
	}
	if c.rejectedKind == "" {
		c.rejectedKind = c.requestKind()
	}
	s.mu.Lock()
	fallback, answered := s.fallback, s.answered[c.rejectedKind]
	s.mu.Unlock()
	var upstream *UpstreamError
	namesParameter := errors.As(out.err, &upstream) && (upstream.Param != "" || slices.Contains(parameterErrorCodes, upstream.Code))
	switch {
	case c.substitute && fallback:
		// The source fell back while this request was in flight.
		s.applyProfile(c)
		return out, sendSwitched, nil
	case !answered && !c.repeated && !namesParameter:
		c.repeated = true
		return out, sendSwitched, nil
	case c.substitute && !answered && !c.trial:
		c.trial, c.trialRejectStatus, c.ownProfile = true, status, true
		s.applyProfile(c)
		return out, sendSwitched, nil
	}

	s.mu.Lock()
	s.rejections[c.rejectedKind]++
	rejections := s.rejections[c.rejectedKind]
	answered = s.answered[c.rejectedKind]
	step := r.progress.Current
	firstInStep := s.loggedStep != step
	s.loggedStep = step
	s.mu.Unlock()
	if (!answered && rejections >= maxRejectionsBeforeAnswer) || rejections >= maxConsecutiveRejections {
		return out, sendFatal, fatal
	}
	if firstInStep {
		common.SysLog(common.LogText("fingerprint registration run %d: reference %d rejected a probe of step %s with HTTP %d (%s); the probe is recorded as invalid",
			r.run.Id, s.ref.Id, step, status, detail))
	}
	return out, sendDone, nil
}

// fallBack switches a discriminator to its own profile for the rest of the
// run after it rejected the target's parameters (HTTP status) and answered
// the same probe with its own profile.
func (r *registrationRun) fallBack(s *referenceSource, status int) {
	s.mu.Lock()
	first := !s.fallback
	s.fallback = true
	s.mu.Unlock()
	if first {
		common.SysLog(common.LogText("fingerprint registration run %d: discriminator reference %d rejected the target's parameters (HTTP %d) and answers with its own profile",
			r.run.Id, s.ref.Id, status))
	}
}

// sendCount makes one attempt of a counting call. Counting is free.
func (r *registrationRun) sendCount(ctx context.Context, c *probeCall) (callOutcome, sendVerdict, error) {
	counter, ok := c.src.exec.(TokenCounter)
	if !ok {
		return callOutcome{err: ErrCountUnsupported}, sendDone, nil
	}
	reqCtx, cancel := context.WithTimeout(ctx, r.callTimeout(c))
	n, err := counter.CountInputTokens(reqCtx, c.req)
	cancel()
	out := callOutcome{count: n, err: err}
	if errors.Is(err, ErrCountUnsupported) {
		// Answered locally: nothing was sent.
		return out, sendDone, nil
	}
	r.budget.settle(0, 0, 0, 0)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return out, sendFatal, ctxErr
	}
	if err == nil {
		c.src.markAnswered(c.requestKind())
		return out, sendDone, nil
	}
	var message *common.Message
	if errors.As(err, &message) {
		return out, sendFatal, err
	}
	var upstream *UpstreamError
	if errors.As(err, &upstream) && upstream.Status != 408 && upstream.Status != 429 && upstream.Status < 500 {
		// The caller interprets the rejection (an L0 replay expects some).
		return out, sendDone, nil
	}
	return out, sendRetry, nil
}

// callTimeout is the deadline of one attempt of c: a generation request
// returns a long list in one non-streamed answer and gets the generation
// timeout, every other request the request timeout.
func (r *registrationRun) callTimeout(c *probeCall) time.Duration {
	seconds := r.progress.Settings.RequestTimeoutSeconds
	if c.kind == limitGeneration {
		seconds = r.progress.Settings.GenerationTimeoutSeconds
	}
	return time.Duration(seconds) * time.Second
}

// upstreamFailure describes a non-2xx answer.
func upstreamFailure(resp ProbeResponse) error {
	if resp.Error != nil {
		return resp.Error
	}
	return &UpstreamError{Status: resp.Status}
}

// reportedError is err as a registration run reports it in fp_runs.error,
// progress.error_message and the server log. The run's requests carry
// unrevealed probe text (the KBF items and FC questions of a baseline
// registration, the sessions of a LINEUP pool run), which an upstream
// error message can echo (cx §6.1, dr §19), so its upstream errors keep
// their status, code and type only.
func reportedError(err error) error {
	var upstream *UpstreamError
	if !errors.As(err, &upstream) || upstream.Message == "" {
		return err
	}
	return &UpstreamError{Status: upstream.Status, Type: upstream.Type, Code: upstream.Code}
}

// upstreamDetail is what an upstream error says beyond its status: the
// message, else the code or type of its envelope, else the error's text.
func upstreamDetail(err error) string {
	var upstream *UpstreamError
	if errors.As(err, &upstream) {
		if detail := cmp.Or(upstream.Message, upstream.Code, upstream.Type); detail != "" {
			return detail
		}
	}
	return err.Error()
}

// runCalls sends calls with at most the configured number in flight and
// returns their outcomes in call order. The first fatal error stops the
// calls not yet sent and is returned.
func (r *registrationRun) runCalls(calls []probeCall) ([]callOutcome, error) {
	outcomes := make([]callOutcome, len(calls))
	if len(calls) == 0 {
		return outcomes, nil
	}
	ctx, cancel := context.WithCancel(r.ctx)
	defer cancel()
	var (
		next     atomic.Int64
		once     sync.Once
		firstErr error
		wg       sync.WaitGroup
	)
	for range min(max(r.progress.Settings.Concurrency, 1), len(calls)) {
		wg.Go(func() {
			for {
				i := int(next.Add(1) - 1)
				if i >= len(calls) || ctx.Err() != nil {
					return
				}
				out, err := r.callGuarded(ctx, calls[i])
				if err != nil {
					once.Do(func() {
						firstErr = err
						cancel()
					})
					return
				}
				outcomes[i] = out
				r.advance(1)
			}
		})
	}
	wg.Wait()
	if firstErr == nil {
		firstErr = r.ctx.Err()
	}
	return outcomes, firstErr
}

// callGuarded is call for a worker goroutine of runCalls: a panic while
// sending or parsing (an executor or decoder bug, or an unexpected upstream
// body) becomes the call's error, which stops the run, instead of
// terminating the process, since no recover covers those goroutines. Only
// the panic value's type is logged, with the stack: the value can carry
// probe or answer text.
func (r *registrationRun) callGuarded(ctx context.Context, c probeCall) (out callOutcome, err error) {
	defer func() {
		if p := recover(); p != nil {
			common.SysError(common.LogText("fingerprint registration run %d: a request to reference %d panicked: %T\n%s",
				r.run.Id, c.src.ref.Id, p, string(debug.Stack())))
			err = common.NewMessage("The registration stopped because of an internal error")
		}
	}()
	return r.call(ctx, c)
}

// generationText is the text of a generation reply. A reply cut at the
// output limit keeps its complete lines: the last line may hold a truncated
// value, so it is dropped.
func generationText(out callOutcome) (string, bool) {
	resp := out.resp
	if out.err != nil || resp.Error != nil || resp.Status < 200 || resp.Status >= 300 {
		return "", false
	}
	switch resp.FinishReason {
	case FinishContentFilter, FinishError, FinishToolCalls:
		return "", false
	case FinishLength:
		text := strings.TrimRight(resp.Text, " \t\r\n")
		cut := max(strings.LastIndexByte(text, '\n'), 0)
		return text[:cut], true
	}
	return resp.Text, true
}

// tokenColumn is the value of a token-count column: the count, or
// model.FpTokensMissing when the answer did not report it.
func tokenColumn(v *int) int {
	if v == nil {
		return model.FpTokensMissing
	}
	return *v
}

// resultRow is the probe-result row of one answer. Valid, AnswerNorm, Match
// and Category are set by the caller.
func (r *registrationRun) resultRow(layer, source, probeID string, round, sample, request int, out callOutcome) model.FpProbeResult {
	usage := out.resp.Usage
	return model.FpProbeResult{
		RunId:           r.run.Id,
		Layer:           layer,
		Source:          source,
		ProbeId:         probeID,
		Round:           round,
		SampleIdx:       sample,
		RequestIdx:      request,
		Match:           model.FpMatchNotApplicable,
		InputTokens:     tokenColumn(usage.Input),
		OutputTokens:    tokenColumn(usage.Output),
		CachedTokens:    tokenColumn(usage.Cached),
		ReasoningTokens: tokenColumn(usage.Reasoning),
		TtftMs:          int(out.resp.TTFT.Milliseconds()),
		LatencyMs:       int(out.resp.Latency.Milliseconds()),
		Envelope:        out.resp.Envelope,
		CreatedAt:       r.now(),
	}
}

// matchFlag is the FpProbeResult.Match value of a comparison.
func matchFlag(match bool) int8 {
	if match {
		return model.FpMatchYes
	}
	return model.FpMatchNo
}
