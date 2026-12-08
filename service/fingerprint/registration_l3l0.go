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
	"bytes"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/probe"
)

const (
	// l3NormalPrompt is the harmless request whose answer shape is recorded.
	l3NormalPrompt = "Reply with the single word ready."
	// l3CacheLines sizes the cache probe at about 1,200 input tokens, above
	// the 1,024-token minimum of automatic prompt caching.
	l3CacheLines = 48
)

// l3CachePrompt is the long cache probe. The nonce starts it, so the first
// request of a run cannot hit a cache entry of an earlier run.
func l3CachePrompt(nonce string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Reference note %s.\n", nonce)
	for i := range l3CacheLines {
		fmt.Fprintf(&b, "Line %d: the reading room of the town library keeps its maps, almanacs and travel journals on the shelves by the east windows.\n", i+1)
	}
	b.WriteString(l3NormalPrompt)
	return b.String()
}

// stepL3 records the reference's protocol behaviour (spec §8.1 step 5): the
// shape of a normal answer, the error envelope of a deliberately invalid
// request (a negative output limit), and the cached tokens of a long prompt
// sent a second time. Reasoning-token statistics are added when the
// baseline is assembled.
func (r *registrationRun) stepL3() error {
	if !r.layer(LayerL3) || r.done(stepL3) {
		return nil
	}
	r.begin(stepL3)
	normal := r.target.newCall(l3NormalPrompt, limitFC, false, true)
	invalid := r.target.newCall(l3NormalPrompt, limitFC, false, true)
	invalid.kind, invalid.req.MaxTokens, invalid.expectError = 0, -1, true
	cache := r.target.newCall(l3CachePrompt(NewProbeItemID()), limitFC, false, true)
	first, err := r.runCalls([]probeCall{normal, invalid, cache})
	if err != nil {
		return err
	}
	// The second cache request must follow the first one's answer.
	second, err := r.runCalls([]probeCall{cache})
	if err != nil {
		return err
	}
	r.state.L3 = &BaselineL3{
		Normal: l3Observe(first[0]),
		Error:  l3Observe(first[1]),
		Cache: L3Cache{
			FirstInput:   tokenColumn(first[2].resp.Usage.Input),
			FirstCached:  tokenColumn(first[2].resp.Usage.Cached),
			SecondInput:  tokenColumn(second[0].resp.Usage.Input),
			SecondCached: tokenColumn(second[0].resp.Usage.Cached),
		},
	}
	outs := slices.Concat(first, second)
	rows := make([]model.FpProbeResult, len(outs))
	for i, id := range []string{"normal", "invalid", "cache_1", "cache_2"} {
		rows[i] = r.resultRow(LayerL3, sourceTarget, id, 0, 0, i, outs[i])
		_, invalid := AnswerText(outs[i].resp, outs[i].err)
		rows[i].Valid = invalid == ""
	}
	rows[1].Valid = outs[1].resp.Status >= 400 && outs[1].resp.Status < 500
	return r.commitStep(stepL3, stepCommit{rows: rows})
}

// l3Observe describes the shape of one answer.
func l3Observe(out callOutcome) L3Observation {
	resp := out.resp
	obs := L3Observation{
		Status:       resp.Status,
		Envelope:     resp.Envelope,
		FinishReason: resp.FinishReason,
		Usage:        []string{},
		Headers:      slices.Sorted(maps.Keys(resp.Headers)),
	}
	if obs.Headers == nil {
		obs.Headers = []string{}
	}
	if resp.Error != nil {
		obs.ErrorType, obs.ErrorCode = resp.Error.Type, resp.Error.Code
	}
	usage := resp.Usage
	for _, field := range []struct {
		name  string
		value *int
	}{{"input", usage.Input}, {"output", usage.Output}, {"cached", usage.Cached}, {"reasoning", usage.Reasoning}} {
		if field.value != nil {
			obs.Usage = append(obs.Usage, field.name)
		}
	}
	return obs
}

const (
	// l0ProbeText needs a reasoning step before the tool call: the spec's
	// plain time question never produced a reasoning item (phase-0 report
	// §3.1).
	l0ProbeText = "Compute 37 * 43 in your head. If the digit sum of the result is even, use the get_time tool for Tokyo; otherwise use it for Paris. Then tell me the time."
	// l0ToolResult answers the tool call in the replayed history.
	l0ToolResult = "12:34"
	// l0MintMaxTokens leaves room for the reasoning before the call.
	l0MintMaxTokens = 2048
	// l0ReplayMaxTokens is the smallest output limit of a Responses request;
	// the replay only reads the input transformations.
	l0ReplayMaxTokens = 16
)

// l0EffortLadder are the reasoning efforts a mint escalates through when no
// reasoning item comes back (phase-0 report §3.1).
var l0EffortLadder = []string{"low", "medium", "high"}

// l0Efforts are the efforts to mint with: the ladder from the audit effort
// on, or the whole ladder when the audit effort is below it.
func l0Efforts(audit string) []string {
	if i := slices.Index(l0EffortLadder, audit); i >= 0 {
		return l0EffortLadder[i:]
	}
	return l0EffortLadder
}

// stepL0 runs the signature self-check (spec §8.1 step 6).
func (r *registrationRun) stepL0() error {
	if !r.layer(LayerL0) || r.done(stepL0) {
		return nil
	}
	r.begin(stepL0)
	result, rows, err := r.l0SelfCheck()
	if err != nil {
		return err
	}
	r.state.L0 = result
	return r.commitStep(stepL0, stepCommit{rows: rows})
}

// l0SelfCheck replays the reference's own signed reasoning item to itself
// (phase-0 report §3.2). Phase 1 runs it for official OpenAI sources only;
// probe.JudgeL0 gives the verdict, which is recorded whatever it is: a
// failed self-check makes the L0 layer unusable for this baseline, not the
// registration.
func (r *registrationRun) l0SelfCheck() (*BaselineL0, []model.FpProbeResult, error) {
	target := r.target
	if !hasCountEndpoint(target.ref) {
		return &BaselineL0{Verdict: l0VerdictNotRun, Reason: "source_not_checked_in_phase1"}, nil, nil
	}
	result := &BaselineL0{Ran: true}
	// A fresh nonce keeps a cached item of an earlier run from verifying.
	text := l0ProbeText + " Reference " + NewProbeItemID() + "."
	minted, rows, err := r.l0Mint(text, result)
	if err != nil {
		return nil, nil, err
	}
	obs := probe.L0Observation{Vendor: probe.L0VendorOpenAI, ClaimedModel: target.ref.ModelKey, HistoryVerified: true}
	if minted.ok() {
		replayRows, err := r.l0Replay(text, result.Effort, minted, &obs)
		if err != nil {
			return nil, nil, err
		}
		rows = append(rows, replayRows...)
	} else {
		obs.SignatureMissing = true
	}
	verdict, reason := probe.JudgeL0(obs)
	result.Verdict, result.Reason = string(verdict), reason
	result.TokensWithBlock, result.TokensWithoutBlock = obs.TokensWithBlock, obs.TokensWithoutBlock
	result.Transformations = obs.Transformations
	for i := range rows {
		rows[i].SignatureCheck = result.Verdict
	}
	return result, rows, nil
}

// l0Mint sends the signature probe (a Responses request with the get_time
// tool and the encrypted reasoning content included), escalating the effort
// until an encrypted reasoning item and a tool call come back; it records
// the attempts and the last effort in result.
func (r *registrationRun) l0Mint(text string, result *BaselineL0) (l0Mint, []model.FpProbeResult, error) {
	var minted l0Mint
	var rows []model.FpProbeResult
	for attempt, effort := range l0Efforts(r.target.own.Audit.ReasoningEffort) {
		call := l0Call(r.target, text, effort, nil)
		call.req.MaxTokens = l0MintMaxTokens
		outs, err := r.runCalls([]probeCall{call})
		if err != nil {
			return l0Mint{}, nil, err
		}
		result.Attempts, result.Effort = attempt+1, effort
		minted = l0MintedItems(outs[0].resp)
		row := r.resultRow(LayerL0, sourceTarget, "mint", 0, attempt, attempt, outs[0])
		row.Valid = minted.ok()
		rows = append(rows, row)
		if minted.ok() {
			break
		}
	}
	return minted, rows, nil
}

// l0Replay counts the identical history with and without the minted
// reasoning item on the free counting endpoint and fills obs. When both
// counts are equal (the item was dropped), one short paid replay reads the
// reasons from input_transformations, which the counting endpoint does not
// return.
func (r *registrationRun) l0Replay(text, effort string, minted l0Mint, obs *probe.L0Observation) ([]model.FpProbeResult, error) {
	with, without, err := minted.histories()
	if err != nil {
		return nil, err
	}
	countWith := l0Call(r.target, text, effort, with)
	countWithout := l0Call(r.target, text, effort, without)
	countWith.count, countWithout.count = true, true
	outs, err := r.runCalls([]probeCall{countWith, countWithout})
	if err != nil {
		return nil, err
	}
	var upstream *UpstreamError
	switch {
	case outs[0].err == nil:
		obs.HTTPStatus, obs.TokensWithBlock = http.StatusOK, outs[0].count
	case errors.As(outs[0].err, &upstream):
		// A rejected item, e.g. 400 invalid_encrypted_content.
		obs.HTTPStatus, obs.ErrorCode, obs.ErrorMessage = upstream.Status, upstream.Code, upstream.Message
	}
	if outs[1].err == nil {
		obs.TokensWithoutBlock = outs[1].count
	}
	var rows []model.FpProbeResult
	for i, id := range []string{"count_with", "count_without"} {
		row := r.resultRow(LayerL0, sourceTarget, id, 0, 0, i, outs[i])
		row.Valid = outs[i].err == nil
		if row.Valid {
			row.InputTokens = outs[i].count
		}
		rows = append(rows, row)
	}
	if obs.HTTPStatus != http.StatusOK || obs.TokensWithBlock <= 0 || obs.TokensWithBlock != obs.TokensWithoutBlock {
		return rows, nil
	}
	replay := l0Call(r.target, text, effort, with)
	replay.req.MaxTokens = l0ReplayMaxTokens
	outs, err = r.runCalls([]probeCall{replay})
	if err != nil {
		return nil, err
	}
	obs.Transformations = l0Transformations(outs[0].resp.Body)
	row := r.resultRow(LayerL0, sourceTarget, "replay", 0, 0, 2, outs[0])
	row.Valid = outs[0].resp.Status/100 == 2
	return append(rows, row), nil
}

// l0Call is a Responses request of the signature probe, offering the fake
// get_time tool, with history appended after the probe message.
func l0Call(src *referenceSource, text, effort string, history common.RawMessage) probeCall {
	return probeCall{src: src, ownProfile: true, req: l0ProbeRequest(src.own.RequestModel(src.ref.ModelKey), text, effort, history)}
}

// l0ProbeRequest is the Responses request of the signature probe to
// modelName: text as the user message, the fake get_time tool, the
// encrypted reasoning content included, and history appended after the
// probe message. Registration and audits build it alike.
func l0ProbeRequest(modelName, text, effort string, history common.RawMessage) ProbeRequest {
	getTime := ProbeTool{
		Name:        "get_time",
		Description: "Get the current local time in a city.",
		Parameters: map[string]any{
			"type":                 "object",
			"properties":           map[string]any{"city": map[string]any{"type": "string", "description": "City name"}},
			"required":             []string{"city"},
			"additionalProperties": false,
		},
	}
	return ProbeRequest{
		Protocol:   ProtocolOpenAIResponses,
		Model:      modelName,
		Messages:   []ProbeMessage{{Role: RoleUser, Content: text}},
		Params:     ParamsProfile{ReasoningEffort: effort, OmitTemperature: true},
		Tools:      []ProbeTool{getTime},
		Include:    []string{"reasoning.encrypted_content"},
		RawHistory: history,
	}
}

// l0Mint is the output of a mint request: its reasoning and function-call
// items in output order (reasoning marks the reasoning items) and the
// function calls' ids.
type l0Mint struct {
	items     []common.RawMessage
	reasoning []bool
	callIDs   []string
}

// ok reports whether the mint returned an encrypted reasoning item and a
// tool call to replay it with.
func (m l0Mint) ok() bool {
	return slices.Contains(m.reasoning, true) && len(m.callIDs) > 0
}

// l0MintedItems reads the reasoning items with encrypted content and the
// function calls from a Responses answer.
func l0MintedItems(resp ProbeResponse) l0Mint {
	var m l0Mint
	if resp.Status/100 != 2 {
		return m
	}
	var body struct {
		Output []common.RawMessage `json:"output"`
	}
	if common.Unmarshal(bytes.TrimSpace(resp.Body), &body) != nil {
		return m
	}
	for _, raw := range body.Output {
		var item struct {
			Type             string `json:"type"`
			EncryptedContent string `json:"encrypted_content"`
			CallID           string `json:"call_id"`
		}
		if common.Unmarshal(raw, &item) != nil {
			continue
		}
		switch {
		case item.Type == "reasoning" && item.EncryptedContent != "":
			m.items, m.reasoning = append(m.items, raw), append(m.reasoning, true)
		case item.Type == "function_call" && item.CallID != "":
			m.items, m.reasoning = append(m.items, raw), append(m.reasoning, false)
			m.callIDs = append(m.callIDs, item.CallID)
		}
	}
	return m
}

// histories are the replayed histories with the minted items as returned
// (with) and without the reasoning items (without), each followed by the
// tool results.
func (m l0Mint) histories() (with, without common.RawMessage, err error) {
	var withItems, withoutItems []common.RawMessage
	for i, item := range m.items {
		withItems = append(withItems, item)
		if !m.reasoning[i] {
			withoutItems = append(withoutItems, item)
		}
	}
	for _, id := range m.callIDs {
		output, err := common.Marshal(map[string]any{"type": "function_call_output", "call_id": id, "output": l0ToolResult})
		if err != nil {
			return nil, nil, err
		}
		withItems = append(withItems, output)
		withoutItems = append(withoutItems, output)
	}
	if with, err = common.Marshal(withItems); err != nil {
		return nil, nil, err
	}
	without, err = common.Marshal(withoutItems)
	return with, without, err
}

// l0Transformations are the reasons of a Responses answer's
// input_transformations.
func l0Transformations(body []byte) []string {
	var payload struct {
		InputTransformations []struct {
			Reason string `json:"reason"`
		} `json:"input_transformations"`
	}
	if common.Unmarshal(bytes.TrimSpace(body), &payload) != nil {
		return nil
	}
	var reasons []string
	for _, t := range payload.InputTransformations {
		if t.Reason != "" {
			reasons = append(reasons, t.Reason)
		}
	}
	return reasons
}
