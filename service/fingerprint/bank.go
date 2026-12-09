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
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/probe"
	"github.com/QuantumNous/new-api/service/fingerprint/stats"
)

// The probe bank keeps secret probe items in batches that are committed
// before use and revealed after retirement (spec §7.1, §12.4). A batch is
// stored sealed (FpProbeBatch.Content, see Seal) together with the RFC 6962
// Merkle root over its items, so that once the root is published nobody,
// the operator included, can change an item without the change showing.
//
// Leaf i of a batch is CanonicalJSON({"batch_id", "nonce", "item"}) of item
// i, in item order. The 32-byte random nonce keeps the leaf hashes of an
// unrevealed batch unguessable: without it anyone could confirm a guessed
// item (a common question with its likely answer) against the root.

const (
	// batchNonceBytes is the size of a batch nonce (hex encoded in content).
	batchNonceBytes = 32
	// batchIDRandomBytes is the random part of a batch id; the id is
	// "<layer>_<hex>" and fits fp_probe_batches.batch_id (varchar(32)).
	batchIDRandomBytes = 10
	// probeItemIDBytes is the size of a probe item id (16 hex characters).
	probeItemIDBytes = 8
	// maxProbeItemIDLen bounds an item id (fp_probe_results.probe_id).
	maxProbeItemIDLen = 64
	// maxBatchModelKeyLen and maxMethodVersionLen are the column sizes of
	// fp_probe_batches.model_key and fp_method_versions.version.
	maxBatchModelKeyLen = 128
	maxMethodVersionLen = 32
)

// batchTransitions are the lifecycle steps of a probe batch: drafts are
// committed to the log, then activated, retired and finally revealed.
var batchTransitions = map[string]string{
	model.FpBatchStatusDraft:     model.FpBatchStatusCommitted,
	model.FpBatchStatusCommitted: model.FpBatchStatusActive,
	model.FpBatchStatusActive:    model.FpBatchStatusRetired,
	model.FpBatchStatusRetired:   model.FpBatchStatusRevealed,
}

// KBFBankItem is a KBF item as a batch stores it: the item with a snapshot
// of its domain's answer rules and the question text, so that a revealed
// batch can be scored and checked without the code that produced it, and
// a later change to a domain never changes how a committed item is scored.
type KBFBankItem struct {
	probe.KBFItem
	// Question is the question as asked, without the answer instruction
	// (probe.KBFQuestionText).
	Question string          `json:"question"`
	Unit     string          `json:"unit,omitempty"`
	Rule     probe.MatchRule `json:"rule"`
	Min      float64         `json:"min"`
	Max      float64         `json:"max"`
	Integer  bool            `json:"integer"`
}

// NewKBFBankItem snapshots domain d's rules and question into a bank item.
func NewKBFBankItem(d probe.KBFDomain, item probe.KBFItem) KBFBankItem {
	item.Domain = d.ID
	return KBFBankItem{
		KBFItem:  item,
		Question: probe.KBFQuestionText(d, item.Subject),
		Unit:     d.Unit,
		Rule:     d.Rule,
		Min:      d.Min,
		Max:      d.Max,
		Integer:  d.Integer,
	}
}

// AnswerDomain is the domain to parse answers to this item with
// (probe.ParseNumericAnswer): the committed rules, not the current code's.
func (it KBFBankItem) AnswerDomain() probe.KBFDomain {
	return probe.KBFDomain{
		ID:      it.Domain,
		Unit:    it.Unit,
		Rule:    it.Rule,
		Min:     it.Min,
		Max:     it.Max,
		Integer: it.Integer,
	}
}

// validate checks the invariants every stored KBF item satisfies.
func (it KBFBankItem) validate() error {
	finite := func(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }
	switch {
	case it.ID == "" || len(it.ID) > maxProbeItemIDLen:
		return fmt.Errorf("fingerprint: KBF item id %q is empty or too long", it.ID)
	case it.Domain == "" || strings.TrimSpace(it.Subject) == "" || strings.TrimSpace(it.Question) == "":
		return fmt.Errorf("fingerprint: KBF item %s has no domain, subject or question", it.ID)
	case it.Rule.Kind != probe.MatchExact && it.Rule.Kind != probe.MatchAbs && it.Rule.Kind != probe.MatchRel:
		return fmt.Errorf("fingerprint: KBF item %s has an unknown match rule %q", it.ID, it.Rule.Kind)
	case !finite(it.Rule.Tol) || it.Rule.Tol < 0 || it.Rule.MinSigDigits < 0:
		return fmt.Errorf("fingerprint: KBF item %s has an invalid match tolerance", it.ID)
	case !finite(it.Min) || !finite(it.Max) || it.Min > it.Max:
		return fmt.Errorf("fingerprint: KBF item %s has an invalid answer range", it.ID)
	case !finite(it.Ref) || it.Ref < it.Min || it.Ref > it.Max || (it.Integer && it.Ref != math.Trunc(it.Ref)):
		return fmt.Errorf("fingerprint: KBF item %s has a reference answer outside its rules", it.ID)
	case it.RefText == "":
		return fmt.Errorf("fingerprint: KBF item %s has no reference answer text", it.ID)
	}
	return nil
}

// validateFCQuestion checks an FC question of a batch: an id, a prompt, at
// least one category, each a distinct normalized answer other than
// probe.FCOther (Categorize compares normalized answers exactly), and a
// column layout keeping between one and all categories separate.
func validateFCQuestion(q probe.FCQuestion) error {
	if q.ID == "" || len(q.ID) > maxProbeItemIDLen {
		return fmt.Errorf("fingerprint: FC question id %q is empty or too long", q.ID)
	}
	if strings.TrimSpace(q.Prompt) == "" {
		return fmt.Errorf("fingerprint: FC question %s has no prompt", q.ID)
	}
	if len(q.Categories) == 0 {
		return fmt.Errorf("fingerprint: FC question %s has no category", q.ID)
	}
	for i, category := range q.Categories {
		if category == "" || category == probe.FCOther || probe.NormalizeFCAnswer(category) != category ||
			slices.Contains(q.Categories[:i], category) {
			return fmt.Errorf("fingerprint: FC question %s has an invalid category %q", q.ID, category)
		}
	}
	if q.Separate < 1 || q.Separate > len(q.Categories) {
		return fmt.Errorf("fingerprint: FC question %s keeps %d of its %d categories separate", q.ID, q.Separate, len(q.Categories))
	}
	return nil
}

// LINEUP session limits (dr §14.1): a session has 3 to 6 turns, a user
// message at most 600 runes and an assistant message at most 2,400.
const (
	lineupMinTurns          = probe.LineupMinTurns
	lineupMaxTurns          = probe.LineupMaxTurns
	lineupMaxUserRunes      = probe.LineupMaxUserRunes
	lineupMaxAssistantRunes = 2400
)

// LineupTurn is one turn of a LINEUP session: the user message and the
// assistant reply the history replays. The last turn's Assistant is empty:
// it is the reply an audit asks for.
type LineupTurn struct {
	User      string `json:"user"`
	Assistant string `json:"assistant"`
}

// LineupSession is a LINEUP item (spec §7.5): a multi-turn conversation
// whose history, up to a chosen turn, is sent identically to the audited
// model and to the reference. ID comes from NewProbeItemID.
type LineupSession struct {
	ID    string       `json:"id"`
	Lang  string       `json:"lang"`
	Topic string       `json:"topic"`
	Turns []LineupTurn `json:"turns"`
}

// validateLineupSession checks a LINEUP session of a batch: an id, 3 to 6
// turns, every user message and every assistant reply but the last non-empty
// and within its length, the last reply empty, and no text (topic included)
// with a term of the sensitive-word deny list of probe.ParseFCPrompts.
func validateLineupSession(s LineupSession) error {
	if s.ID == "" || len(s.ID) > maxProbeItemIDLen {
		return fmt.Errorf("fingerprint: LINEUP session id %q is empty or too long", s.ID)
	}
	if len(s.Turns) < lineupMinTurns || len(s.Turns) > lineupMaxTurns {
		return fmt.Errorf("fingerprint: LINEUP session %s has %d turns, not %d to %d", s.ID, len(s.Turns), lineupMinTurns, lineupMaxTurns)
	}
	if s.Topic != "" && !probe.LineupTextAllowed(s.Topic, lineupMaxUserRunes) {
		return fmt.Errorf("fingerprint: LINEUP session %s has a topic that is not allowed", s.ID)
	}
	last := len(s.Turns) - 1
	for i, turn := range s.Turns {
		if !probe.LineupTextAllowed(turn.User, lineupMaxUserRunes) {
			return fmt.Errorf("fingerprint: LINEUP session %s turn %d has a user message that is empty, too long or not allowed", s.ID, i+1)
		}
		switch {
		case i == last && turn.Assistant != "":
			return fmt.Errorf("fingerprint: LINEUP session %s ends with an assistant reply", s.ID)
		case i < last && !probe.LineupTextAllowed(turn.Assistant, lineupMaxAssistantRunes):
			return fmt.Errorf("fingerprint: LINEUP session %s turn %d has an assistant reply that is empty, too long or not allowed", s.ID, i+1)
		}
	}
	return nil
}

// BatchContent is the plaintext of a probe batch. Items holds one JSON
// value per item, in leaf order: KBFBankItem for a KBF batch,
// probe.FCQuestion for an FC batch and LineupSession for a LINEUP batch
// (decode with KBFItems, FCQuestions or LineupSessions).
type BatchContent struct {
	BatchID       string              `json:"batch_id"`
	Layer         string              `json:"layer"`
	ModelKey      string              `json:"model_key"`
	Nonce         string              `json:"nonce"`
	MethodVersion string              `json:"method_version"`
	Items         []common.RawMessage `json:"items"`
}

// KBFItems decodes and checks the items of a KBF batch.
func (c BatchContent) KBFItems() ([]KBFBankItem, error) {
	if c.Layer != LayerKBF {
		return nil, fmt.Errorf("fingerprint: batch %s is a %s batch, not a KBF batch", c.BatchID, c.Layer)
	}
	items := make([]KBFBankItem, len(c.Items))
	for i, raw := range c.Items {
		if err := common.Unmarshal(raw, &items[i]); err != nil {
			return nil, fmt.Errorf("fingerprint: batch %s item %d: %w", c.BatchID, i, err)
		}
		if err := items[i].validate(); err != nil {
			return nil, err
		}
	}
	return items, nil
}

// FCQuestions decodes and checks the questions of an FC batch.
func (c BatchContent) FCQuestions() ([]probe.FCQuestion, error) {
	if c.Layer != LayerFC {
		return nil, fmt.Errorf("fingerprint: batch %s is a %s batch, not an FC batch", c.BatchID, c.Layer)
	}
	questions := make([]probe.FCQuestion, len(c.Items))
	for i, raw := range c.Items {
		if err := common.Unmarshal(raw, &questions[i]); err != nil {
			return nil, fmt.Errorf("fingerprint: batch %s item %d: %w", c.BatchID, i, err)
		}
		if err := validateFCQuestion(questions[i]); err != nil {
			return nil, err
		}
	}
	return questions, nil
}

// LineupSessions decodes and checks the sessions of a LINEUP batch.
func (c BatchContent) LineupSessions() ([]LineupSession, error) {
	if c.Layer != LayerLineup {
		return nil, fmt.Errorf("fingerprint: batch %s is a %s batch, not a LINEUP batch", c.BatchID, c.Layer)
	}
	sessions := make([]LineupSession, len(c.Items))
	for i, raw := range c.Items {
		if err := common.Unmarshal(raw, &sessions[i]); err != nil {
			return nil, fmt.Errorf("fingerprint: batch %s item %d: %w", c.BatchID, i, err)
		}
		if err := validateLineupSession(sessions[i]); err != nil {
			return nil, err
		}
	}
	return sessions, nil
}

// batchLeaf is the value hashed into Merkle leaf i of a batch.
type batchLeaf struct {
	BatchID string            `json:"batch_id"`
	Nonce   string            `json:"nonce"`
	Item    common.RawMessage `json:"item"`
}

// BatchRoot is the hex RFC 6962 Merkle root over the leaves of c. The
// leaves are canonical JSON, so the root depends on the items' values, not
// on how their JSON text happens to be spelled.
func BatchRoot(c BatchContent) (string, error) {
	if c.BatchID == "" || len(c.Nonce) != 2*batchNonceBytes || len(c.Items) == 0 {
		return "", fmt.Errorf("fingerprint: batch %q needs an id, a %d-byte hex nonce and at least one item",
			c.BatchID, batchNonceBytes)
	}
	if _, err := hex.DecodeString(c.Nonce); err != nil {
		return "", fmt.Errorf("fingerprint: batch %s nonce is not hex", c.BatchID)
	}
	leaves := make([][]byte, len(c.Items))
	for i, item := range c.Items {
		leaf, err := CanonicalJSON(batchLeaf{BatchID: c.BatchID, Nonce: c.Nonce, Item: item})
		if err != nil {
			return "", fmt.Errorf("fingerprint: batch %s item %d: %w", c.BatchID, i, err)
		}
		leaves[i] = leaf
	}
	root := MerkleRoot(leaves)
	return hex.EncodeToString(root[:]), nil
}

// VerifyBatchRoot checks that the items of c hash to the committed root
// rootHex (case-insensitive hex).
func VerifyBatchRoot(c BatchContent, rootHex string) error {
	root, err := BatchRoot(c)
	if err != nil {
		return err
	}
	if !strings.EqualFold(root, strings.TrimSpace(rootHex)) {
		return common.NewMessage("Probe batch {{batch_id}} does not match its Merkle root",
			map[string]any{"batch_id": c.BatchID})
	}
	return nil
}

// BatchItem is the item type of a batch: KBFBankItem for the KBF layer,
// probe.FCQuestion for the FC layer and LineupSession for the LINEUP layer.
type BatchItem interface {
	KBFBankItem | probe.FCQuestion | LineupSession
}

// BuildBatch makes a new draft batch of items for modelKey under method
// version methodVersion. The layer follows from the item type. It assigns a
// random batch id and nonce, computes the Merkle root and seals the
// content with the data key; the returned row is not stored yet, so the
// caller sets BaselineId and inserts it with model.CreateFpProbeBatch. The
// returned BatchContent is the plaintext, for the caller's use only.
//
// Item ids must be unique within the batch; every item must satisfy its
// own rules (a KBF reference answer inside its committed range, FC
// categories that are distinct normalized answers, LINEUP sessions within
// their turn and length limits).
func BuildBatch[T BatchItem](modelKey, methodVersion string, items []T) (*model.FpProbeBatch, BatchContent, error) {
	if len(items) == 0 {
		return nil, BatchContent{}, errors.New("fingerprint: a probe batch needs at least one item")
	}
	if len(modelKey) > maxBatchModelKeyLen || methodVersion == "" || len(methodVersion) > maxMethodVersionLen {
		return nil, BatchContent{}, errors.New("fingerprint: a probe batch needs a model key of at most 128 bytes and a method version")
	}
	var layer string
	ids := make(map[string]bool, len(items))
	for _, item := range items {
		var id string
		var err error
		switch typed := any(item).(type) {
		case KBFBankItem:
			layer, id, err = LayerKBF, typed.ID, typed.validate()
		case probe.FCQuestion:
			layer, id, err = LayerFC, typed.ID, validateFCQuestion(typed)
		case LineupSession:
			layer, id, err = LayerLineup, typed.ID, validateLineupSession(typed)
		}
		if err != nil {
			return nil, BatchContent{}, err
		}
		if ids[id] {
			return nil, BatchContent{}, fmt.Errorf("fingerprint: probe item id %s appears twice in one batch", id)
		}
		ids[id] = true
	}

	content := BatchContent{
		BatchID:       layer + "_" + randomHex(batchIDRandomBytes),
		Layer:         layer,
		ModelKey:      modelKey,
		Nonce:         randomHex(batchNonceBytes),
		MethodVersion: methodVersion,
		Items:         make([]common.RawMessage, len(items)),
	}
	for i, item := range items {
		raw, err := common.Marshal(item)
		if err != nil {
			return nil, BatchContent{}, fmt.Errorf("fingerprint: encode batch item %d: %w", i, err)
		}
		content.Items[i] = raw
	}
	root, err := BatchRoot(content)
	if err != nil {
		return nil, BatchContent{}, err
	}
	plain, err := common.Marshal(content)
	if err != nil {
		return nil, BatchContent{}, err
	}
	sealed, err := Seal(plain)
	if err != nil {
		return nil, BatchContent{}, err
	}
	batch := &model.FpProbeBatch{
		BatchId:          content.BatchID,
		Layer:            layer,
		ModelKey:         modelKey,
		ItemCount:        len(items),
		MerkleRoot:       root,
		Status:           model.FpBatchStatusDraft,
		CreatedAt:        CurrentDeps().Now().Unix(),
		Content:          model.LongText(sealed),
		ContentEncrypted: true,
		CommitLogIndex:   model.FpLogIndexNone,
		RevealLogIndex:   model.FpLogIndexNone,
	}
	return batch, content, nil
}

// OpenBatch returns the plaintext of a stored batch (sealed or revealed)
// after checking that it belongs to the row and still matches the row's
// Merkle root. The row must have been read with its content
// (model.GetFpProbeBatchByBatchID; list queries leave it out).
func OpenBatch(b *model.FpProbeBatch) (BatchContent, error) {
	if b == nil {
		return BatchContent{}, errors.New("fingerprint: nil probe batch")
	}
	if len(b.Content) == 0 {
		return BatchContent{}, fmt.Errorf("fingerprint: the content of batch %s was not loaded", b.BatchId)
	}
	plain := []byte(b.Content)
	if b.ContentEncrypted {
		opened, err := Open(string(b.Content))
		if err != nil {
			return BatchContent{}, err
		}
		plain = opened
	}
	var content BatchContent
	if err := common.Unmarshal(plain, &content); err != nil {
		return BatchContent{}, fmt.Errorf("fingerprint: decode batch %s: %w", b.BatchId, err)
	}
	if content.BatchID != b.BatchId || content.Layer != b.Layer || content.ModelKey != b.ModelKey ||
		len(content.Items) != b.ItemCount {
		return BatchContent{}, common.NewMessage("Probe batch {{batch_id}} content does not match its record",
			map[string]any{"batch_id": b.BatchId})
	}
	if err := VerifyBatchRoot(content, b.MerkleRoot); err != nil {
		return BatchContent{}, err
	}
	return content, nil
}

// CanTransition reports whether a batch may move from status from to
// status to: draft → committed → active → retired → revealed, one step at
// a time and never back.
func CanTransition(from, to string) bool {
	next, ok := batchTransitions[from]
	return ok && next == to
}

// SelectBatch picks the batch of one audit uniformly at random among the
// candidates that are active, used fewer than their max uses, activated
// less than their max days before now (unix seconds) and not excluded by
// batch id (a confirmation audit excludes the batches of the audit it
// confirms, spec §4.2). A batch's limits are those it was committed under
// (FpProbeBatch.MaxUses and MaxDays); maxUses and maxDays apply to a batch
// committed without them. Limits below 1 count as 1. The eligible batches
// are ordered by batch id before drawing, so the choice depends only on
// the set of candidates and the state of r. It returns a pointer into
// candidates, or false when no batch is eligible.
func SelectBatch(candidates []model.FpProbeBatch, maxUses, maxDays int, exclude map[string]bool, now int64, r stats.Rand) (*model.FpProbeBatch, bool) {
	var eligible []int
	for i, b := range candidates {
		if BatchEligible(b, maxUses, maxDays, now) && !exclude[b.BatchId] {
			eligible = append(eligible, i)
		}
	}
	if len(eligible) == 0 || r == nil {
		return nil, false
	}
	slices.SortFunc(eligible, func(a, b int) int { return strings.Compare(candidates[a].BatchId, candidates[b].BatchId) })
	return &candidates[eligible[r.IntN(len(eligible))]], true
}

// BatchEligible reports whether an audit may draw batch b at now: it is
// active, used fewer than its max uses and activated less than its max days
// before now, with the limits SelectBatch applies.
func BatchEligible(b model.FpProbeBatch, maxUses, maxDays int, now int64) bool {
	uses, days := maxUses, maxDays
	if b.MaxUses > 0 {
		uses = b.MaxUses
	}
	if b.MaxDays > 0 {
		days = b.MaxDays
	}
	maxAge := int64(max(days, 1)) * 24 * 60 * 60
	return b.Status == model.FpBatchStatusActive && b.Uses < max(uses, 1) && now-b.ActivatedAt < maxAge
}

// PartitionBatchItems splits items, in order, into batches of size items.
// A last partial batch is kept only when it has at least half of size items
// and at least minSize items (the smallest batch an audit can test, such as
// the KBF layer's minimum of valid answers); smaller remainders are
// dropped, since a short batch would give an audit too few answers. A size
// below 1 gives no batches.
func PartitionBatchItems[T any](items []T, size, minSize int) [][]T {
	if size < 1 {
		return nil
	}
	var batches [][]T
	for start := 0; start < len(items); start += size {
		chunk := items[start:min(start+size, len(items))]
		if 2*len(chunk) < size || len(chunk) < minSize {
			break
		}
		batches = append(batches, slices.Clone(chunk))
	}
	return batches
}

// NewProbeItemID returns a fresh random probe item id: 16 lower-case hex
// characters. The bank assigns it when an item is created, so that results
// recorded before the item is batched already carry its final id.
func NewProbeItemID() string {
	return randomHex(probeItemIDBytes)
}

// randomHex returns n bytes from the system's secure random source as hex.
func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // crypto/rand.Read never returns an error (it crashes instead).
	return hex.EncodeToString(b)
}
