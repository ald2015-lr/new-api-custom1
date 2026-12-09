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
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/judge"
	"github.com/QuantumNous/new-api/service/fingerprint/probe"
)

// The KBF bank of a model is built in generation rounds (spec §7.3,
// phase-0 report §6): the target proposes long-tail
// "name | value" candidates, every discriminator answers each new candidate
// with the target's audit parameters and a candidate survives only when
// every discriminator answer is valid and differs, the target then answers
// the survivors several times (stability), and a stable candidate whose
// first answer no discriminator answer matches is accepted with that answer
// as its reference value. Rounds continue until the target number of items
// is accepted, the round limit is reached or the budget would not cover
// another round and the steps after the rounds; the FC layer runs before
// the rounds, so its actual cost is already spent and counted then. The
// accepted items are shuffled into batches; then the target answers every
// batched item once more (the self-check that gives p0), FreshPasses more
// times (the honest pool of the calibration), and every discriminator
// answers them again (the substitution pools).

// KBF candidate statuses.
const (
	kbfGenerated              = "generated"
	kbfDistinct               = "distinct"
	kbfAccepted               = "accepted"
	kbfSurplus                = "surplus"
	kbfUnbatched              = "unbatched"
	kbfRejectedDiscrimination = "rejected_discrimination"
	kbfRejectedStability      = "rejected_stability"
	kbfRejectedRecheck        = "rejected_recheck"
)

// Why KBF generation stopped (BaselineKBF.Stopped).
const (
	kbfStopTarget    = "target"
	kbfStopMaxRounds = "max_rounds"
	kbfStopBudget    = "budget"
)

// kbfNoAnswer is the reason of a KBF answer the request did not deliver.
const kbfNoAnswer = "no_answer"

// kbfCandidate is one generated KBF entry on its way into the bank.
type kbfCandidate struct {
	ID      string `json:"id"`
	Domain  string `json:"domain"`
	Subject string `json:"subject"`
	// Gen is the value the target gave when it generated the entry.
	Gen    float64 `json:"gen"`
	Round  int     `json:"round"`
	Status string  `json:"status"`
	// Disc are the discriminators' valid answers, kept between the
	// discrimination and the stability step of the candidate's round.
	Disc    []float64 `json:"disc,omitempty"`
	Ref     float64   `json:"ref,omitempty"`
	RefText string    `json:"ref_text,omitempty"`
}

// kbfState is the KBF part of a run's working state. A rejected candidate
// leaves Candidates when its step commits, so the state (rewritten by every
// step) does not grow with the rejections and keeps no more secret text
// than needed; Seen still keeps it from being proposed again.
type kbfState struct {
	// Rounds is the number of completed generation rounds and RoundUSD what
	// they cost.
	Rounds   int     `json:"rounds"`
	RoundUSD float64 `json:"round_usd"`
	Stopped  string  `json:"stopped,omitempty"`
	// Seen are the kbfSeenKey of every candidate generated so far; Generated
	// counts them, Known counts the ones skipped because an earlier bank of
	// the model already holds them, and Rejected counts the rejected ones by
	// status.
	Seen       []string        `json:"seen"`
	Generated  int             `json:"generated"`
	Known      int             `json:"known"`
	Rejected   map[string]int  `json:"rejected"`
	Candidates []*kbfCandidate `json:"candidates"`
	// Batches are the item ids of each batch, set when generation stops.
	Batches [][]string `json:"batches,omitempty"`
	KSelf   int        `json:"k_self"`
	NSelf   int        `json:"n_self"`
	P0      float64    `json:"p0"`
}

func kbfRoundStep(round int, phase string) string {
	return fmt.Sprintf("kbf_r%02d_%s", round, phase)
}

// kbfSeenKey identifies a candidate for deduplication across rounds: a
// short hash of its domain and normalized subject, which does not keep the
// subject itself.
func kbfSeenKey(domain, subject string) string {
	sum := sha256.Sum256([]byte(domain + "\x00" + probe.NormalizeSubject(subject)))
	return hex.EncodeToString(sum[:8])
}

// knownKBFKeys returns the kbfSeenKey of every item in the model's existing
// KBF batches, whatever their status, loading them once per run. Phase 2
// reveals retired batches; an item of an earlier bank that came back in a
// new secret batch would be answered like the target by a substitute that
// looks the revealed answers up. A sealed batch that cannot be opened is
// skipped: it can never be revealed either.
func (r *registrationRun) knownKBFKeys() (map[string]bool, error) {
	if r.knownKBF != nil {
		return r.knownKBF, nil
	}
	batches, _, err := model.ListFpProbeBatches(model.FpProbeBatchFilter{Layer: LayerKBF, ModelKey: r.target.ref.ModelKey}, 0, 0)
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	for _, b := range batches {
		stored, err := model.GetFpProbeBatchByBatchID(b.BatchId)
		if err != nil {
			return nil, err
		}
		content, err := OpenBatch(stored)
		var items []KBFBankItem
		if err == nil {
			items, err = content.KBFItems()
		}
		if err != nil {
			common.SysError(common.LogText("fingerprint registration run %d: KBF batch %s is skipped when filtering repeated items: %v",
				r.run.Id, b.BatchId, err))
			continue
		}
		for _, item := range items {
			known[kbfSeenKey(item.Domain, item.Subject)] = true
		}
	}
	r.knownKBF = known
	return known, nil
}

// dropRejected removes the rejected candidates from the state and counts
// them by status.
func (k *kbfState) dropRejected() {
	if k.Rejected == nil {
		k.Rejected = map[string]int{}
	}
	k.Candidates = slices.DeleteFunc(k.Candidates, func(c *kbfCandidate) bool {
		switch c.Status {
		case kbfRejectedDiscrimination, kbfRejectedStability, kbfRejectedRecheck:
			k.Rejected[c.Status]++
			return true
		}
		return false
	})
}

// stepKBF builds the KBF bank and its calibration passes.
func (r *registrationRun) stepKBF() error {
	if !r.layer(LayerKBF) {
		return nil
	}
	for !r.done(stepKBFSelect) {
		round := r.state.KBF.Rounds + 1
		if !r.done(kbfRoundStep(round, "generate")) {
			if stop := r.kbfStopReason(round); stop != "" {
				if err := r.kbfSelect(stop); err != nil {
					return err
				}
				break
			}
		}
		if err := r.kbfRound(round); err != nil {
			return err
		}
	}
	return r.kbfPasses()
}

// kbfStopReason says why no further generation round starts, or "". The
// budget check adds to the run's spending so far (L1, FC and the earlier
// rounds) the average cost of a round and the plan's estimate of the steps
// after the rounds.
func (r *registrationRun) kbfStopReason(round int) string {
	accepted := len(r.kbfCandidates(0, kbfAccepted))
	switch {
	case accepted >= r.progress.Options.KBFTargetItems:
		return kbfStopTarget
	case round > r.progress.Settings.KBFMaxGenerationRounds:
		return kbfStopMaxRounds
	case round == 1 || accepted < max((r.def.Suite.KBF.BatchSize+1)/2, r.def.Thresholds.KBFMinValid):
		// Without one batch (kbfSelect's minimum) the run needs more items
		// whatever they cost; the budget guard stops it if it must.
		return ""
	}
	spent, _ := r.budget.totals()
	roundUSD := r.state.KBF.RoundUSD / float64(round-1)
	if spent+roundUSD+r.plan.postRoundUSD > r.budget.maxUSD {
		return kbfStopBudget
	}
	return ""
}

// kbfRound runs the steps of one generation round that are not committed.
func (r *registrationRun) kbfRound(round int) error {
	phases := []struct {
		name string
		run  func(int) error
	}{
		{"generate", r.kbfGenerate},
		{"discriminate", r.kbfDiscriminate},
		{"stability", r.kbfStability},
	}
	for _, phase := range phases {
		if r.done(kbfRoundStep(round, phase.name)) {
			continue
		}
		if err := phase.run(round); err != nil {
			return err
		}
	}
	return nil
}

// kbfGenerate asks the target for candidates of every domain, one request
// per domain with a rotating diversity hint, and keeps the entries that are
// new for their domain: neither generated earlier in the run nor an item of
// an earlier bank of the model (knownKBFKeys).
func (r *registrationRun) kbfGenerate(round int) error {
	step := kbfRoundStep(round, "generate")
	r.begin(step)
	known, err := r.knownKBFKeys()
	if err != nil {
		return err
	}
	domains := r.kbfDomains()
	hints := probe.KBFDiversityHints
	// The rotation starts at an offset drawn for the run, so registering the
	// same model again does not send the same generation prompts.
	offset := r.rand("kbf", "hints").IntN(len(hints))
	calls := make([]probeCall, len(domains))
	for i, d := range domains {
		hint := hints[(offset+(round-1)*len(domains)+i)%len(hints)]
		prompt := probe.KBFGenerationPrompt(d, r.progress.Settings.KBFGenerationPerRequest, hint)
		calls[i] = r.target.newCall(prompt, limitGeneration, false, false)
	}
	outs, err := r.runCalls(calls)
	if err != nil {
		return err
	}
	k := &r.state.KBF
	seen := make(map[string]bool, len(k.Seen))
	for _, key := range k.Seen {
		seen[key] = true
	}
	rows := make([]model.FpProbeResult, 0, len(outs))
	for i, out := range outs {
		d := domains[i]
		text, ok := generationText(out)
		added := 0
		for _, candidate := range probe.ParseKBFCandidates(text, d) {
			key := kbfSeenKey(d.ID, candidate.Subject)
			if seen[key] {
				continue
			}
			seen[key] = true
			k.Seen = append(k.Seen, key)
			if known[key] {
				k.Known++
				continue
			}
			k.Generated++
			added++
			k.Candidates = append(k.Candidates, &kbfCandidate{
				ID: NewProbeItemID(), Domain: d.ID, Subject: candidate.Subject, Gen: candidate.Value.Value,
				Round: round, Status: kbfGenerated,
			})
		}
		row := r.resultRow(LayerKBF, sourceGeneration, d.ID, round, 0, i, out)
		row.Valid = ok
		row.AnswerNorm = strconv.Itoa(added)
		rows = append(rows, row)
	}
	k.RoundUSD += r.budget.stepCost()
	return r.commitStep(step, stepCommit{rows: rows})
}

// kbfDiscriminate has every discriminator answer the round's new candidates
// DiscriminatorPasses times. A candidate stays when every answer is valid
// and differs from the generated value: a candidate a substitute also knows
// cannot tell the two apart.
func (r *registrationRun) kbfDiscriminate(round int) error {
	step := kbfRoundStep(round, "discriminate")
	r.begin(step)
	candidates := r.kbfCandidates(round, kbfGenerated)
	type request struct {
		src   *referenceSource
		pass  int
		group []*kbfCandidate
	}
	var calls []probeCall
	var requests []request
	for _, src := range r.discs {
		for pass := 1; pass <= r.def.Suite.KBF.DiscriminatorPasses; pass++ {
			rng := r.rand("kbf", strconv.Itoa(round), "discriminate", src.key, strconv.Itoa(pass))
			for _, group := range r.kbfRequests(candidates, rng) {
				calls = append(calls, r.kbfCall(src, group, false))
				requests = append(requests, request{src, pass, group})
			}
		}
	}
	outs, err := r.runCalls(calls)
	if err != nil {
		return err
	}
	rejected := map[string]bool{}
	var rows []model.FpProbeResult
	for i, out := range outs {
		req := requests[i]
		for k, answer := range r.kbfAnswers(out, req.group) {
			c := req.group[k]
			row := r.kbfRow(sourceSelection+req.src.key, round, req.pass-1, i, k, c, answer, out)
			if answer.Valid {
				same := r.domains[c.Domain].Rule.Match(answer.Value, c.Gen)
				row.Match = matchFlag(same)
				rejected[c.ID] = rejected[c.ID] || same
				c.Disc = append(c.Disc, answer.Value)
			} else {
				rejected[c.ID] = true
			}
			rows = append(rows, row)
		}
	}
	for _, c := range candidates {
		c.Status = kbfDistinct
		if rejected[c.ID] {
			c.Status = kbfRejectedDiscrimination
		}
	}
	r.state.KBF.dropRejected()
	r.state.KBF.RoundUSD += r.budget.stepCost()
	return r.commitStep(step, stepCommit{rows: rows})
}

// kbfStability has the target answer the round's distinct candidates
// StabilityPasses times with its audit parameters and VariantPasses times
// with its variant parameters (spec §7.3 step 3). A candidate whose answers
// are all valid and agree pairwise under the domain rule gets the first
// answer as its reference value, and is accepted unless a discriminator
// answer matches that value (the discrimination is checked again against
// the reference value, which may differ from the generated one).
func (r *registrationRun) kbfStability(round int) error {
	step := kbfRoundStep(round, "stability")
	r.begin(step)
	kbf := r.def.Suite.KBF
	candidates := r.kbfCandidates(round, kbfDistinct)
	passes := kbf.StabilityPasses + kbf.VariantPasses
	position := make(map[string]int, len(candidates))
	for i, c := range candidates {
		position[c.ID] = i
	}
	var calls []probeCall
	var groups [][]*kbfCandidate
	var passOf []int
	for pass := range passes {
		rng := r.rand("kbf", strconv.Itoa(round), "stability", strconv.Itoa(pass))
		for _, group := range r.kbfRequests(candidates, rng) {
			calls = append(calls, r.kbfCall(r.target, group, pass >= kbf.StabilityPasses))
			groups = append(groups, group)
			passOf = append(passOf, pass)
		}
	}
	outs, err := r.runCalls(calls)
	if err != nil {
		return err
	}
	answers := make([][]probe.ParsedNumber, len(candidates))
	for i := range answers {
		answers[i] = make([]probe.ParsedNumber, passes)
	}
	parsed := make([][]probe.ParsedNumber, len(outs))
	for i, out := range outs {
		parsed[i] = r.kbfAnswers(out, groups[i])
		for k, answer := range parsed[i] {
			answers[position[groups[i][k].ID]][passOf[i]] = answer
		}
	}
	for i, c := range candidates {
		rule := r.domains[c.Domain].Rule
		c.Status = kbfRejectedStability
		if kbfStable(answers[i], rule) {
			c.Ref, c.RefText, c.Status = answers[i][0].Value, answers[i][0].Norm, kbfAccepted
			if slices.ContainsFunc(c.Disc, func(v float64) bool { return rule.Match(v, c.Ref) }) {
				c.Status = kbfRejectedRecheck
			}
		}
		c.Disc = nil
	}
	var rows []model.FpProbeResult
	for i, out := range outs {
		for k, answer := range parsed[i] {
			c := groups[i][k]
			row := r.kbfRow(sourceSelection+sourceTarget, round, passOf[i], i, k, c, answer, out)
			if first := answers[position[c.ID]][0]; answer.Valid && first.Valid {
				row.Match = matchFlag(r.domains[c.Domain].Rule.Match(answer.Value, first.Value))
			}
			rows = append(rows, row)
		}
	}
	r.state.KBF.dropRejected()
	r.state.KBF.Rounds = round
	r.state.KBF.RoundUSD += r.budget.stepCost()
	return r.commitStep(step, stepCommit{rows: rows})
}

// kbfStable reports whether every answer is valid and every two of them
// agree under rule.
func kbfStable(answers []probe.ParsedNumber, rule probe.MatchRule) bool {
	for i, a := range answers {
		if !a.Valid {
			return false
		}
		for _, b := range answers[:i] {
			if !rule.Match(a.Value, b.Value) {
				return false
			}
		}
	}
	return len(answers) > 0
}

// kbfSelect ends generation: it shuffles the accepted items, keeps at most
// the target number of them (a random choice, so the domains of the last
// round are not favoured) and splits them into batches of BatchSize,
// dropping a last batch below half size or below KBFMinValid items (an
// audit of it could never reach the KBF layer's minimum of valid answers).
func (r *registrationRun) kbfSelect(stop string) error {
	r.begin(stepKBFSelect)
	batchSize := r.def.Suite.KBF.BatchSize
	accepted := r.kbfCandidates(0, kbfAccepted)
	rng := r.rand("kbf", "select")
	rng.Shuffle(len(accepted), func(i, j int) { accepted[i], accepted[j] = accepted[j], accepted[i] })
	keep := min(r.progress.Options.KBFTargetItems, len(accepted))
	for _, c := range accepted[keep:] {
		c.Status = kbfSurplus
	}
	accepted = accepted[:keep]
	ids := make([]string, len(accepted))
	for i, c := range accepted {
		ids[i] = c.ID
	}
	minValid := r.def.Thresholds.KBFMinValid
	batches := PartitionBatchItems(ids, batchSize, minValid)
	if len(batches) == 0 {
		return common.NewMessage("Only {{count}} KBF items passed selection; one batch needs at least {{min}}",
			map[string]any{"count": len(accepted), "min": max((batchSize+1)/2, minValid)})
	}
	batched := map[string]bool{}
	for _, batch := range batches {
		for _, id := range batch {
			batched[id] = true
		}
	}
	for _, c := range accepted {
		if !batched[c.ID] {
			c.Status = kbfUnbatched
		}
	}
	r.state.KBF.Batches = batches
	r.state.KBF.Stopped = stop
	return r.commitStep(stepKBFSelect, stepCommit{})
}

// kbfPasses runs the passes over the batched items: the self-check, the
// fresh passes and every discriminator's substitution passes.
func (r *registrationRun) kbfPasses() error {
	items := r.kbfBatchedItems()
	if !r.done(stepKBFSelf) {
		r.begin(stepKBFSelf)
		rows, valid, disagree, err := r.kbfPass(r.target, sourceSelf, 1, items, stepKBFSelf)
		if err != nil {
			return err
		}
		if valid == 0 {
			return common.NewMessage("The KBF self-check produced no valid answer")
		}
		p0 := judge.KBFP0(disagree, valid, r.def.Thresholds)
		if math.IsNaN(p0) {
			return fmt.Errorf("fingerprint: p0 of %d disagreements in %d answers is not a probability", disagree, valid)
		}
		r.state.KBF.KSelf, r.state.KBF.NSelf, r.state.KBF.P0 = disagree, valid, p0
		if err := r.commitStep(stepKBFSelf, stepCommit{rows: rows}); err != nil {
			return err
		}
	}
	type pass struct {
		step, source string
		src          *referenceSource
		number       int
	}
	var passes []pass
	for n := 1; n <= r.def.Suite.KBF.FreshPasses; n++ {
		passes = append(passes, pass{fmt.Sprintf("kbf_fresh_%d", n), sourceFresh, r.target, n})
	}
	for _, src := range r.discs {
		for n := 1; n <= r.def.Suite.Calibration.DiscriminatorPasses; n++ {
			passes = append(passes, pass{fmt.Sprintf("kbf_subst_%s_%d", src.key, n), sourceSubstitute + src.key, src, n})
		}
	}
	for _, p := range passes {
		if r.done(p.step) {
			continue
		}
		r.begin(p.step)
		rows, _, _, err := r.kbfPass(p.src, p.source, p.number, items, p.step)
		if err != nil {
			return err
		}
		if err := r.commitStep(p.step, stepCommit{rows: rows}); err != nil {
			return err
		}
	}
	return nil
}

// kbfPass has src answer every item once, in requests shuffled by the
// pass's own random stream, and returns the probe results (round = pass)
// with the number of valid answers and of valid answers that disagree with
// the reference value.
func (r *registrationRun) kbfPass(src *referenceSource, source string, pass int, items []*kbfCandidate, stream string) ([]model.FpProbeResult, int, int, error) {
	groups := r.kbfRequests(items, r.rand("kbf", stream))
	calls := make([]probeCall, len(groups))
	for i, group := range groups {
		calls[i] = r.kbfCall(src, group, false)
	}
	outs, err := r.runCalls(calls)
	if err != nil {
		return nil, 0, 0, err
	}
	var rows []model.FpProbeResult
	valid, disagree := 0, 0
	for i, out := range outs {
		for k, answer := range r.kbfAnswers(out, groups[i]) {
			c := groups[i][k]
			row := r.kbfRow(source, pass, 0, i, k, c, answer, out)
			if answer.Valid {
				same := r.domains[c.Domain].Rule.Match(answer.Value, c.Ref)
				row.Match = matchFlag(same)
				valid++
				if !same {
					disagree++
				}
			}
			rows = append(rows, row)
		}
	}
	return rows, valid, disagree, nil
}

// kbfDomains are the domains selected for this registration, in method
// order.
func (r *registrationRun) kbfDomains() []probe.KBFDomain {
	domains := make([]probe.KBFDomain, 0, len(r.progress.Options.KBFDomains))
	for _, id := range r.progress.Options.KBFDomains {
		domains = append(domains, r.domains[id])
	}
	return domains
}

// kbfCandidates lists the candidates with status, of round (any round for
// 0), in generation order.
func (r *registrationRun) kbfCandidates(round int, status string) []*kbfCandidate {
	var out []*kbfCandidate
	for _, c := range r.state.KBF.Candidates {
		if c.Status == status && (round == 0 || c.Round == round) {
			out = append(out, c)
		}
	}
	return out
}

// kbfBatchedItems lists the batched items in batch order.
func (r *registrationRun) kbfBatchedItems() []*kbfCandidate {
	byID := make(map[string]*kbfCandidate, len(r.state.KBF.Candidates))
	for _, c := range r.state.KBF.Candidates {
		byID[c.ID] = c
	}
	var items []*kbfCandidate
	for _, batch := range r.state.KBF.Batches {
		for _, id := range batch {
			items = append(items, byID[id])
		}
	}
	return items
}

// kbfRequests shuffles items with rng and splits them into requests of
// ItemsPerRequest questions.
func (r *registrationRun) kbfRequests(items []*kbfCandidate, rng *rand.Rand) [][]*kbfCandidate {
	order := slices.Clone(items)
	rng.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
	return slices.Collect(slices.Chunk(order, max(r.def.Suite.KBF.ItemsPerRequest, 1)))
}

// kbfCall is the request that asks src the questions of group: the single
// question prompt for one item, the numbered multi-question prompt for
// several.
func (r *registrationRun) kbfCall(src *referenceSource, group []*kbfCandidate, variant bool) probeCall {
	if len(group) == 1 {
		c := group[0]
		return src.newCall(probe.RenderKBFQuestion(r.domains[c.Domain], c.Subject), limitKBF, variant, false)
	}
	questions := make([]string, len(group))
	for i, c := range group {
		questions[i] = probe.KBFQuestionText(r.domains[c.Domain], c.Subject)
	}
	return src.newCall(probe.RenderKBFMulti(questions), limitKBF, variant, false)
}

// kbfAnswers parses the answers of one request to the questions of group.
func (r *registrationRun) kbfAnswers(out callOutcome, group []*kbfCandidate) []probe.ParsedNumber {
	text, invalid := AnswerText(out.resp, out.err)
	if invalid != "" {
		answers := make([]probe.ParsedNumber, len(group))
		for i := range answers {
			answers[i].Reason = kbfNoAnswer
		}
		return answers
	}
	if len(group) == 1 {
		return []probe.ParsedNumber{probe.ParseNumericAnswer(text, r.domains[group[0].Domain])}
	}
	domains := make([]probe.KBFDomain, len(group))
	for i, c := range group {
		domains[i] = r.domains[c.Domain]
	}
	return probe.ParseKBFMulti(text, len(group), domains)
}

// kbfRow is the probe result of the answer to question k of a request. The
// request's tokens are recorded on the row of its first question; the rows
// of its other questions have them missing.
func (r *registrationRun) kbfRow(source string, round, sample, request, k int, c *kbfCandidate, answer probe.ParsedNumber, out callOutcome) model.FpProbeResult {
	row := r.resultRow(LayerKBF, source, c.ID, round, sample, request, out)
	if k > 0 {
		missing := model.FpTokensMissing
		row.InputTokens, row.OutputTokens, row.CachedTokens, row.ReasoningTokens = missing, missing, missing, missing
	}
	row.Valid = answer.Valid
	row.AnswerNorm = answer.Norm
	return row
}
