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

// The LINEUP session pool (dr §14): a run of kind lineup_pool asks the
// model's reference for the user side of each session (a script), then
// rolls the conversation out turn by turn with the reference's replies, and
// seals the sessions into draft LINEUP batches. A batch can be committed
// only after root's spot check (ReviewLineupBatch). The run uses the
// registration machinery: the confirmed plan hash, the budget guard, the
// retries and the sealed working state, through the fingerprint_register
// task (RunRegistration routes it here).

// Bounds of the LINEUP pool options; the session and batch counts follow
// the lineup_sessions_per_batch and lineup_batches settings.
const (
	minLineupSessionsPerBatch = 8
	maxLineupSessionsPerBatch = 200
	minLineupBatches          = 1
	maxLineupBatches          = 20
)

// lineupCallAttempts is how often a script or a reply of one session is
// asked for (the first request and two retries) before the session is
// dropped (dr §14.2).
const lineupCallAttempts = 3

// lineupChunkSessions is the number of sessions one step generates; a
// resumed run starts again at the first uncommitted chunk.
const lineupChunkSessions = 8

// Steps of a LINEUP pool run besides the generation chunks.
const (
	stepLineupPlan    = "lineup_plan"
	stepLineupBatches = "lineup_batches"
)

// Probe-result sources of a LINEUP pool run: the script request of a
// session and the reference's replies of its rollout.
const (
	sourceLineupScript  = "script"
	sourceLineupRollout = "rollout"
)

// Why a session was dropped (lineupSessionState.Dropped).
const (
	lineupDroppedScript  = "script"
	lineupDroppedRollout = "rollout"
	lineupDroppedInvalid = "invalid"
)

// Assumptions of the LINEUP pool estimate: the tokens of one generated user
// message and of one reply, which the script prompt asks to keep short.
const (
	planLineupUserTokens  = 50
	planLineupReplyTokens = 250
)

// Console messages: a batch that is not a LINEUP draft awaiting its spot
// check, and an active method version (or none) that cannot audit, so
// work that needs its audit suite asks for a new version.
const (
	errNotLineupReview = "Probe batch {{batch_id}} is not a LINEUP batch awaiting review"
	errNoAuditSuite    = "The audit method version has no audit suite; activate a new method version"
)

// LineupPoolOptions choose a LINEUP pool generation. Zero values take the
// lineup_sessions_per_batch, lineup_batches and registration_max_usd
// settings. The run generates SessionsPerBatch × Batches sessions.
type LineupPoolOptions struct {
	SessionsPerBatch int     `json:"sessions_per_batch"`
	Batches          int     `json:"batches"`
	MaxUSD           float64 `json:"max_usd"`
}

// LineupPoolPlan is the estimate of a LINEUP pool generation an
// administrator confirms. Hash covers the reference row, the resolved
// options, the settings and the method version, so a confirmation is
// refused once any of them changed.
type LineupPoolPlan struct {
	ReferenceID   int64                `json:"reference_id"`
	ModelKey      string               `json:"model_key"`
	MethodVersion string               `json:"method_version"`
	Options       LineupPoolOptions    `json:"options"`
	Settings      RegistrationSettings `json:"settings"`
	Sessions      int                  `json:"sessions"`
	Steps         []PlanStep           `json:"steps"`
	Requests      int                  `json:"requests"`
	InputTokens   int64                `json:"input_tokens"`
	OutputTokens  int64                `json:"output_tokens"`
	CostUSD       float64              `json:"cost_usd"`
	MaxUSD        float64              `json:"max_usd"`
	Hash          string               `json:"hash"`
}

// lineupPoolState is the sealed working state of a LINEUP pool run: every
// planned session with its script and the replies so far.
type lineupPoolState struct {
	Sessions []*lineupSessionState `json:"sessions"`
}

// lineupSessionState is one planned session: Turns user messages (the
// script), the reference's replies to the first Turns-1 of them, and why
// the session was dropped, if it was.
type lineupSessionState struct {
	ID      string   `json:"id"`
	Lang    string   `json:"lang"`
	Topic   string   `json:"topic"`
	Turns   int      `json:"turns"`
	Users   []string `json:"users,omitempty"`
	Replies []string `json:"replies,omitempty"`
	Dropped string   `json:"dropped,omitempty"`
}

// session is the batch item of a session whose rollout is complete.
func (s *lineupSessionState) session() LineupSession {
	out := LineupSession{ID: s.ID, Lang: s.Lang, Topic: s.Topic, Turns: make([]LineupTurn, len(s.Users))}
	for i, user := range s.Users {
		out.Turns[i].User = user
		if i < len(s.Replies) {
			out.Turns[i].Assistant = s.Replies[i]
		}
	}
	return out
}

// history is the conversation that asks for the reply to user message t
// (1-based): U1, A1, …, U(t-1), A(t-1), Ut.
func (s *lineupSessionState) history(t int) []ProbeMessage {
	messages := make([]ProbeMessage, 0, 2*t-1)
	for i := range t - 1 {
		messages = append(messages, ProbeMessage{Role: RoleUser, Content: s.Users[i]},
			ProbeMessage{Role: RoleAssistant, Content: s.Replies[i]})
	}
	return append(messages, ProbeMessage{Role: RoleUser, Content: s.Users[t-1]})
}

// lineupSessionTurns is the number of turns of the i-th session of a pool:
// 3 to 6 in turn, so the audits' turn choice meets every history length.
func lineupSessionTurns(i int) int {
	return probe.LineupMinTurns + i%(probe.LineupMaxTurns-probe.LineupMinTurns+1)
}

// lineupSessionsNeeded is the fewest sessions a LINEUP batch must hold for
// an audit to draw its turns and spares from it (dr §6.3).
func lineupSessionsNeeded(def MethodDefinition) int {
	spare := 0
	if def.Suite.Audit != nil {
		spare = def.Suite.Audit.Lineup.SpareTurns
	}
	return max(def.Suite.Lineup.Turns+spare, 1)
}

// PlanLineupPool estimates the LINEUP pool generation of ref, the reference
// of the audited model, without calling any upstream. Options left zero
// take their defaults; s nil reads the current settings. The plan follows
// the active method version, which must have an audit suite. Its Hash is
// what the administrator confirms; NewLineupPoolRun turns the confirmed
// plan into a run.
func PlanLineupPool(ref *model.FpReference, opts LineupPoolOptions, s *operation_setting.FingerprintSetting) (LineupPoolPlan, error) {
	if s == nil {
		s = operation_setting.GetFingerprintSetting()
	}
	// The working state and the batches are sealed with the data key.
	if _, err := DataKey(); err != nil {
		return LineupPoolPlan{}, err
	}
	version, err := model.GetActiveFpMethodVersion()
	if err != nil {
		return LineupPoolPlan{}, err
	}
	if version == nil {
		return LineupPoolPlan{}, common.NewMessage(errNoAuditSuite)
	}
	def, err := LoadMethodDefinition(version)
	if err != nil {
		return LineupPoolPlan{}, err
	}
	opts.SessionsPerBatch = cmp.Or(opts.SessionsPerBatch, s.LineupSessionsPerBatch)
	opts.Batches = cmp.Or(opts.Batches, s.LineupBatches)
	opts.MaxUSD = cmp.Or(opts.MaxUSD, s.RegistrationMaxUSD)
	settings := RegistrationSettings{
		Concurrency:              s.RegistrationConcurrency,
		RequestTimeoutSeconds:    s.RequestTimeoutSeconds,
		GenerationTimeoutSeconds: s.GenerationTimeoutSeconds,
	}
	return planLineupPool(ref, opts, settings, version, def)
}

// planLineupPool is PlanLineupPool with the resolved options, the method
// and the settings given; a run recomputes its plan with it to check the
// confirmed hash.
func planLineupPool(ref *model.FpReference, opts LineupPoolOptions, settings RegistrationSettings, version *model.FpMethodVersion, def MethodDefinition) (LineupPoolPlan, error) {
	if def.Suite.Audit == nil {
		return LineupPoolPlan{}, common.NewMessage(errNoAuditSuite)
	}
	if settings.Concurrency < 1 || settings.RequestTimeoutSeconds < 1 || settings.GenerationTimeoutSeconds < 1 {
		return LineupPoolPlan{}, errors.New("fingerprint: registration settings must be positive")
	}
	need := lineupSessionsNeeded(def)
	minPerBatch := max(minLineupSessionsPerBatch, need)
	for _, b := range []struct {
		name     string
		ok       bool
		min, max any
	}{
		{"lineup_sessions_per_batch", opts.SessionsPerBatch >= minPerBatch && opts.SessionsPerBatch <= maxLineupSessionsPerBatch, minPerBatch, maxLineupSessionsPerBatch},
		{"lineup_batches", opts.Batches >= minLineupBatches && opts.Batches <= maxLineupBatches, minLineupBatches, maxLineupBatches},
		// NaN fails the comparison.
		{"max_usd", opts.MaxUSD > 0 && opts.MaxUSD <= maxRegistrationUSD, 0, maxRegistrationUSD},
	} {
		if !b.ok {
			return LineupPoolPlan{}, common.NewMessage("Registration option {{name}} must be between {{min}} and {{max}}",
				map[string]any{"name": b.name, "min": b.min, "max": b.max})
		}
	}
	if err := checkRegistrationReferences(ref, nil, RegistrationOptions{}); err != nil {
		return LineupPoolPlan{}, err
	}
	profile, err := ReferenceProfileOf(ref)
	if err != nil {
		return LineupPoolPlan{}, err
	}
	plan := LineupPoolPlan{
		ReferenceID:   ref.Id,
		ModelKey:      ref.ModelKey,
		MethodVersion: version.Version,
		Options:       opts,
		Settings:      settings,
		Sessions:      opts.SessionsPerBatch * opts.Batches,
		Steps:         estimateLineupPool(ref, profile, opts.SessionsPerBatch*opts.Batches),
		MaxUSD:        opts.MaxUSD,
	}
	for _, step := range plan.Steps {
		plan.Requests += step.Requests
		plan.InputTokens += step.InputTokens
		plan.OutputTokens += step.OutputTokens
		plan.CostUSD += step.CostUSD
	}
	plan.Hash, err = lineupPoolPlanHash(ref, opts, settings, version)
	return plan, err
}

// estimateLineupPool estimates the script and rollout requests of sessions
// sessions of the reference ref answering with profile.
func estimateLineupPool(ref *model.FpReference, profile ReferenceProfile, sessions int) []PlanStep {
	scriptOutput := int64(probe.LineupMaxTurns * planLineupUserTokens)
	if profileReasons(profile) {
		scriptOutput += planGenerationReasoningTokens
	}
	scriptOutput = min(scriptOutput, int64(profile.Limits.Generation))
	script := PlanStep{Name: "lineup_script", Note: fmt.Sprintf(
		"One request per session for its %d to %d user messages, about %d tokens each; a reply that does not parse is asked again up to twice (not included).",
		probe.LineupMinTurns, probe.LineupMaxTurns, planLineupUserTokens)}
	addPlanRequests(&script, ref, sessions,
		estimateTokens(probe.LineupScriptPrompt(probe.LineupTopics[0].Text, probe.LineupMaxTurns, probe.LineupTopics[0].Lang)), scriptOutput)

	reply := expectedOutput(profile, planLineupReplyTokens, limitLineup)
	rollout := PlanStep{Name: "lineup_rollout", Note: fmt.Sprintf(
		"The reference answers every user message but the last of each session with the conversation so far (sessions of 3 to 6 turns in turn), about %d tokens per message and %d per reply; an invalid reply is asked again up to twice (not included), then the session is dropped.",
		planLineupUserTokens, reply)}
	for i := range sessions {
		for t := 1; t < lineupSessionTurns(i); t++ {
			input := int64(8 + t*planLineupUserTokens + (t-1)*int(reply))
			addPlanRequests(&rollout, ref, 1, input, reply)
		}
	}
	return []PlanStep{script, rollout}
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

// lineupPoolPlanHash is the hex SHA-256 of the canonical JSON of what a
// LINEUP pool plan depends on.
func lineupPoolPlanHash(ref *model.FpReference, opts LineupPoolOptions, settings RegistrationSettings, version *model.FpMethodVersion) (string, error) {
	canonical, err := CanonicalJSON(struct {
		Kind          string               `json:"kind"`
		Reference     planReference        `json:"reference"`
		Options       LineupPoolOptions    `json:"options"`
		Settings      RegistrationSettings `json:"settings"`
		MethodVersion string               `json:"method_version"`
		SuiteHash     string               `json:"suite_hash"`
	}{model.FpRunKindLineupPool, planReferenceOf(ref), opts, settings, version.Version, strings.ToLower(version.SuiteHash)})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}

// NewLineupPoolRun returns the pending run (kind lineup_pool, budget line
// lineup_pool) of a confirmed plan; it refuses when the active method
// version is not the plan's. The caller inserts the run with
// model.CreateFpRun and starts the fingerprint_register system task with
// its id.
func NewLineupPoolRun(ref *model.FpReference, plan LineupPoolPlan) (*model.FpRun, error) {
	if ref == nil || ref.Id != plan.ReferenceID || plan.Hash == "" || plan.MethodVersion == "" {
		return nil, errors.New("fingerprint: the plan does not belong to this reference")
	}
	active, err := model.GetActiveFpMethodVersion()
	if err != nil {
		return nil, err
	}
	if active == nil || active.Version != plan.MethodVersion {
		return nil, common.NewMessage("The estimate has changed, please review it again")
	}
	opts := plan.Options
	progress := RegistrationProgress{
		PlanHash:         plan.Hash,
		DiscriminatorIDs: []int64{},
		Options:          RegistrationOptions{Layers: []string{LayerLineup}, KBFDomains: []string{}, MaxUSD: opts.MaxUSD},
		Settings:         plan.Settings,
		Completed:        []string{},
		Steps:            []RegistrationStep{},
		Lineup:           &opts,
	}
	text, err := common.Marshal(progress)
	if err != nil {
		return nil, err
	}
	return &model.FpRun{
		Kind:          model.FpRunKindLineupPool,
		ModelKey:      ref.ModelKey,
		ReferenceId:   ref.Id,
		MethodVersion: plan.MethodVersion,
		Status:        model.FpRunStatusPending,
		Progress:      string(text),
		BudgetLine:    model.FpBudgetLineLineupPool,
		CreatedAt:     CurrentDeps().Now().Unix(),
		LogIndex:      model.FpLogIndexNone,
	}, nil
}

// RunLineupPool executes the LINEUP pool run runID: it loads the confirmed
// plan, checks that the reference and the method are unchanged, and runs
// the steps not committed yet, reporting progress in requests against the
// plan's estimate. On success the run lists its draft LINEUP batches,
// which wait for root's spot check. On failure the run is failed
// (cancelled when ctx was cancelled) and the committed sessions are kept;
// running it again resumes. A run that already succeeded is left alone.
func RunLineupPool(ctx context.Context, runID int64, progress func(done, total int)) (err error) {
	run, err := model.GetFpRun(runID)
	if err != nil {
		return err
	}
	if run.Kind != model.FpRunKindLineupPool {
		return fmt.Errorf("fingerprint: run %d is not a LINEUP pool generation", runID)
	}
	if run.Status == model.FpRunStatusSucceeded {
		return nil
	}
	r := &registrationRun{ctx: ctx, deps: CurrentDeps(), run: run, report: progress}
	defer func() {
		if p := recover(); p != nil {
			common.SysError(common.LogText("fingerprint LINEUP pool run %d panicked: %T\n%s", runID, p, string(debug.Stack())))
			err = r.fail(common.NewMessage("The registration stopped because of an internal error"))
		}
	}()
	if err := r.prepareLineup(); err != nil {
		return r.fail(err)
	}
	for _, step := range []func() error{r.stepLineupPlan, r.stepLineupGenerate, r.stepLineupBatches, r.finishLineup} {
		if err := step(); err != nil {
			return r.fail(err)
		}
	}
	return nil
}

// prepareLineup loads the run's plan and state, checks that the reference
// and the method did not change since the plan was confirmed, builds the
// reference's executor and marks the run running.
func (r *registrationRun) prepareLineup() error {
	if _, err := DataKey(); err != nil {
		return err
	}
	if err := common.UnmarshalJsonStr(r.run.Progress, &r.progress); err != nil {
		return fmt.Errorf("fingerprint: decode the progress of run %d: %w", r.run.Id, err)
	}
	if r.progress.Lineup == nil {
		return fmt.Errorf("fingerprint: run %d has no LINEUP pool options", r.run.Id)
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
	if r.state.Lineup == nil {
		r.state.Lineup = &lineupPoolState{}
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
	active, err := model.GetActiveFpMethodVersion()
	if err != nil {
		return err
	}
	if active == nil || active.Version != r.run.MethodVersion {
		return changed
	}
	if r.def, err = LoadMethodDefinition(active); err != nil {
		return err
	}
	plan, err := planLineupPool(ref, *r.progress.Lineup, r.progress.Settings, active, r.def)
	if err != nil {
		return err
	}
	if plan.Hash != r.progress.PlanHash {
		return changed
	}
	r.plan = RegistrationPlan{ReferenceID: plan.ReferenceID, ModelKey: plan.ModelKey, MethodVersion: plan.MethodVersion,
		Requests: plan.Requests, MaxUSD: plan.MaxUSD, Hash: plan.Hash}
	if r.target, err = r.newSource(ref, sourceTarget); err != nil {
		return err
	}
	startedAt := r.run.StartedAt
	if startedAt == 0 {
		startedAt = r.now()
	}
	r.run.Status = model.FpRunStatusRunning
	common.SysLog(common.LogText("fingerprint LINEUP pool run %d model %s: started", r.run.Id, r.run.ModelKey))
	return model.UpdateFpRun(r.run.Id, map[string]any{
		"status": model.FpRunStatusRunning, "started_at": startedAt, "finished_at": int64(0), "error": "",
	})
}

// stepLineupPlan plans the sessions: an id, a topic (LineupTopics in an
// order drawn from the run's random stream, cycling) and a number of
// turns each.
func (r *registrationRun) stepLineupPlan() error {
	if r.done(stepLineupPlan) {
		return nil
	}
	r.begin(stepLineupPlan)
	opts := r.progress.Lineup
	order := r.rand("lineup", "topics").Perm(len(probe.LineupTopics))
	sessions := make([]*lineupSessionState, opts.SessionsPerBatch*opts.Batches)
	for i := range sessions {
		topic := probe.LineupTopics[order[i%len(order)]]
		sessions[i] = &lineupSessionState{ID: NewProbeItemID(), Lang: topic.Lang, Topic: topic.Text, Turns: lineupSessionTurns(i)}
	}
	r.state.Lineup.Sessions = sessions
	return r.commitStep(stepLineupPlan, stepCommit{})
}

func lineupChunkStep(i int) string {
	return fmt.Sprintf("lineup_g%03d", i+1)
}

// stepLineupGenerate generates the sessions chunk by chunk, each chunk a
// step of its own.
func (r *registrationRun) stepLineupGenerate() error {
	sessions := r.state.Lineup.Sessions
	for i := 0; i*lineupChunkSessions < len(sessions); i++ {
		step := lineupChunkStep(i)
		if r.done(step) {
			continue
		}
		r.begin(step)
		chunk := sessions[i*lineupChunkSessions : min((i+1)*lineupChunkSessions, len(sessions))]
		rows, err := r.lineupChunk(chunk)
		if err != nil {
			return err
		}
		if err := r.commitStep(step, stepCommit{rows: rows}); err != nil {
			return err
		}
	}
	return nil
}

// lineupChunk writes the scripts of the chunk's sessions and rolls them
// out, all sessions of a turn together. A script or reply that is not
// usable after lineupCallAttempts requests drops its session. The probe
// results keep the counts and token figures of every request, never a
// text.
func (r *registrationRun) lineupChunk(chunk []*lineupSessionState) ([]model.FpProbeResult, error) {
	var rows []model.FpProbeResult
	// Scripts.
	pending := slices.Clone(chunk)
	for attempt := 0; attempt < lineupCallAttempts && len(pending) > 0; attempt++ {
		calls := make([]probeCall, len(pending))
		for i, s := range pending {
			calls[i] = r.target.newCall(probe.LineupScriptPrompt(s.Topic, s.Turns, s.Lang), limitGeneration, false, false)
		}
		outs, err := r.runCalls(calls)
		if err != nil {
			return nil, err
		}
		var retry []*lineupSessionState
		for i, s := range pending {
			text, ok := generationText(outs[i])
			users, parsed := []string(nil), false
			if ok {
				users, parsed = probe.ParseLineupScript(text, s.Turns)
			}
			row := r.resultRow(LayerLineup, sourceLineupScript, s.ID, attempt, 0, 0, outs[i])
			row.Valid, row.AnswerNorm = parsed, strconv.Itoa(len(users))
			rows = append(rows, row)
			if parsed {
				s.Users = users
				continue
			}
			retry = append(retry, s)
		}
		pending = retry
	}
	for _, s := range pending {
		s.Dropped = lineupDroppedScript
	}
	// Rollout: the reply to user message t of every live session that has
	// a message after it.
	for t := 1; t < probe.LineupMaxTurns; t++ {
		pending = pending[:0]
		for _, s := range chunk {
			if s.Dropped == "" && t < s.Turns {
				pending = append(pending, s)
			}
		}
		for attempt := 0; attempt < lineupCallAttempts && len(pending) > 0; attempt++ {
			calls := make([]probeCall, len(pending))
			for i, s := range pending {
				calls[i] = r.target.newCall(s.Users[t-1], limitLineup, false, false)
				calls[i].req.Messages = s.history(t)
			}
			outs, err := r.runCalls(calls)
			if err != nil {
				return nil, err
			}
			var retry []*lineupSessionState
			for i, s := range pending {
				text, invalid := AnswerText(outs[i].resp, outs[i].err)
				valid := invalid == "" && probe.LineupTextAllowed(text, lineupMaxAssistantRunes)
				row := r.resultRow(LayerLineup, sourceLineupRollout, s.ID, attempt, t, t, outs[i])
				row.Valid = valid
				rows = append(rows, row)
				if valid {
					s.Replies = append(s.Replies, text)
					continue
				}
				retry = append(retry, s)
			}
			pending = retry
		}
		for _, s := range pending {
			s.Dropped = lineupDroppedRollout
		}
	}
	return rows, nil
}

// stepLineupBatches seals the complete sessions into draft LINEUP batches
// of the reference's model: lineup_sessions_per_batch sessions each, a
// last partial batch kept only with at least half as many and at least the
// sessions an audit draws (PartitionBatchItems).
func (r *registrationRun) stepLineupBatches() error {
	if r.done(stepLineupBatches) {
		return nil
	}
	r.begin(stepLineupBatches)
	var usable []LineupSession
	dropped := 0
	for _, s := range r.state.Lineup.Sessions {
		if s.Dropped == "" {
			session := s.session()
			if validateLineupSession(session) == nil {
				usable = append(usable, session)
				continue
			}
			s.Dropped = lineupDroppedInvalid
		}
		dropped++
	}
	perBatch, need := r.progress.Lineup.SessionsPerBatch, lineupSessionsNeeded(r.def)
	groups := PartitionBatchItems(usable, perBatch, need)
	if len(groups) == 0 {
		return common.NewMessage("Only {{count}} usable LINEUP sessions were produced; at least {{min}} are needed",
			map[string]any{"count": len(usable), "min": max(need, (perBatch+1)/2)})
	}
	var batches []*model.FpProbeBatch
	r.state.BatchIDs = nil
	for _, group := range groups {
		batch, _, err := BuildBatch(r.target.ref.ModelKey, r.run.MethodVersion, group)
		if err != nil {
			return err
		}
		batches = append(batches, batch)
		r.state.BatchIDs = append(r.state.BatchIDs, batch.BatchId)
	}
	common.SysLog(common.LogText("fingerprint LINEUP pool run %d: %d sessions in %d draft batches, %d sessions dropped",
		r.run.Id, len(usable), len(batches), dropped))
	return r.commitStep(stepLineupBatches, stepCommit{batches: batches})
}

// finishLineup marks the run succeeded with its batch ids and its
// spending; the maintenance task settles it into the registration pool.
func (r *registrationRun) finishLineup() error {
	batchIDs, err := common.Marshal(r.state.BatchIDs)
	if err != nil {
		return err
	}
	r.progress.Current = ""
	progressText, err := common.Marshal(r.progress)
	if err != nil {
		return err
	}
	usd, tokens := r.budget.totals()
	if err := model.UpdateFpRun(r.run.Id, map[string]any{
		"status":        model.FpRunStatusSucceeded,
		"finished_at":   r.now(),
		"error":         "",
		"batch_ids":     model.LongText(batchIDs),
		"progress":      string(progressText),
		"cost_estimate": usd,
		"tokens_used":   tokens,
	}); err != nil {
		return err
	}
	if r.report != nil {
		total := max(r.plan.Requests, r.doneRequests, 1)
		r.report(total, total)
	}
	common.SysLog(common.LogText("fingerprint LINEUP pool run %d model %s: succeeded with %d draft batches awaiting review (%.4f USD)",
		r.run.Id, r.run.ModelKey, len(r.state.BatchIDs), usd))
	return nil
}

// LineupReview is a draft LINEUP batch awaiting its spot check, with its
// decrypted sessions (root only; never logged, never cached).
type LineupReview struct {
	BatchID   string          `json:"batch_id"`
	ModelKey  string          `json:"model_key"`
	CreatedAt int64           `json:"created_at"`
	Sessions  []LineupSession `json:"sessions"`
}

// LineupReviewDecision is root's decision on a LINEUP batch: Approve
// records the spot check; Drop names sessions to remove instead, which
// rebuilds the batch without them (the rebuilt batch needs its own
// approval). Exactly one of them is set.
type LineupReviewDecision struct {
	Approve bool     `json:"approve"`
	Drop    []string `json:"drop"`
}

// lineupReviewBatch is the batch batchID (locked in tx when tx is not nil;
// the id compared exactly) when it is a draft LINEUP batch without a
// review, with its content; otherwise the refusal.
func lineupReviewBatch(tx *gorm.DB, batchID string) (*model.FpProbeBatch, BatchContent, error) {
	refused := common.NewMessage(errNotLineupReview, map[string]any{"batch_id": batchID})
	var batch *model.FpProbeBatch
	var err error
	if tx != nil {
		batch, err = model.LockFpProbeBatch(tx, batchID)
	} else {
		batch, err = model.GetFpProbeBatchByBatchID(batchID)
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, BatchContent{}, refused
	}
	if err != nil {
		return nil, BatchContent{}, err
	}
	if batch.BatchId != batchID || batch.Layer != LayerLineup || batch.Status != model.FpBatchStatusDraft || batch.ReviewedAt > 0 {
		return nil, BatchContent{}, refused
	}
	content, err := OpenBatch(batch)
	if err != nil {
		return nil, BatchContent{}, err
	}
	return batch, content, nil
}

// GetLineupReview returns the draft LINEUP batch batchID with its decrypted
// sessions for root's spot check (dr §14.3), or the refusal when it is not
// a LINEUP draft awaiting review.
func GetLineupReview(batchID string) (*LineupReview, error) {
	batch, content, err := lineupReviewBatch(nil, batchID)
	if err != nil {
		return nil, err
	}
	sessions, err := content.LineupSessions()
	if err != nil {
		return nil, err
	}
	return &LineupReview{BatchID: batch.BatchId, ModelKey: batch.ModelKey, CreatedAt: batch.CreatedAt, Sessions: sessions}, nil
}

// ReviewLineupBatch applies root's (user reviewer's) decision on the draft
// LINEUP batch batchID (dr §14.3) and returns the id of the rebuilt batch
// ("" when none was built). Approve sets reviewed_at and reviewed_by, after
// which the batch may be committed. Drop rebuilds the batch without the
// named sessions under a new batch id and nonce, unreviewed, and discards
// the old draft in the same transaction (its row stays for the run that
// made it); when fewer sessions remain than an audit draws, the old draft
// is discarded and nothing is rebuilt. An unknown session id, both or
// neither of Approve and Drop are refused.
func ReviewLineupBatch(batchID string, decision LineupReviewDecision, reviewer int) (string, error) {
	if decision.Approve == (len(decision.Drop) > 0) {
		return "", common.NewMessage("Invalid parameters")
	}
	now := CurrentDeps().Now().Unix()
	rebuilt := ""
	err := model.DB.Transaction(func(tx *gorm.DB) error {
		batch, content, err := lineupReviewBatch(tx, batchID)
		if err != nil {
			return err
		}
		if decision.Approve {
			reviewed, err := model.ReviewFpDraftBatch(tx, batch.BatchId, now, reviewer)
			if err == nil && !reviewed {
				err = common.NewMessage(errNotLineupReview, map[string]any{"batch_id": batchID})
			}
			return err
		}
		sessions, err := content.LineupSessions()
		if err != nil {
			return err
		}
		drop := map[string]bool{}
		for _, id := range decision.Drop {
			if !slices.ContainsFunc(sessions, func(s LineupSession) bool { return s.ID == id }) {
				return common.NewMessage("Invalid parameters")
			}
			drop[id] = true
		}
		kept := slices.DeleteFunc(sessions, func(s LineupSession) bool { return drop[s.ID] })
		discarded, err := model.DiscardFpDraftBatch(tx, batch.BatchId)
		if err != nil {
			return err
		}
		if !discarded {
			return common.NewMessage(errNotLineupReview, map[string]any{"batch_id": batchID})
		}
		def, err := activeMethodDefinitionTx(tx)
		if err != nil {
			return err
		}
		if len(kept) < lineupSessionsNeeded(def) {
			return nil
		}
		row, _, err := BuildBatch(batch.ModelKey, content.MethodVersion, kept)
		if err != nil {
			return err
		}
		row.BaselineId = batch.BaselineId
		if err := model.CreateFpProbeBatch(tx, row); err != nil {
			return err
		}
		rebuilt = row.BatchId
		return nil
	})
	if err != nil {
		return "", err
	}
	if decision.Approve {
		common.SysLog(common.LogText("fingerprint LINEUP batch %s approved by user %d", batchID, reviewer))
	} else {
		common.SysLog(common.LogText("fingerprint LINEUP batch %s discarded by user %d after dropping %d sessions; rebuilt as %q",
			batchID, reviewer, len(decision.Drop), rebuilt))
	}
	return rebuilt, nil
}

// activeMethodDefinitionTx is the definition of the active method version,
// read with tx; without one, the refusal that asks for a new version.
func activeMethodDefinitionTx(tx *gorm.DB) (MethodDefinition, error) {
	active, err := model.GetActiveFpMethodVersionTx(tx)
	if err != nil {
		return MethodDefinition{}, err
	}
	if active == nil {
		return MethodDefinition{}, common.NewMessage(errNoAuditSuite)
	}
	return LoadMethodDefinition(active)
}
