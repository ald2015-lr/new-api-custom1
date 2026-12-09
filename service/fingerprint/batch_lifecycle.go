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
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"gorm.io/gorm"
)

// The batch lifecycle (spec §12.4) moves probe batches draft → committed →
// active → retired → revealed. A commit publishes the batch's Merkle root
// and the limits it is used under in a batch_commit entry before any audit
// can use it; activation waits until a Rekor-confirmed checkpoint covers
// that entry; retirement follows the committed limits; and the reveal
// publishes the plaintext in a batch_reveal entry once every run that used
// the batch is logged. Each transition is state-driven and idempotent, so
// the hourly task may run on any master, any number of times.

const secondsPerDay = 24 * 60 * 60

// Reasons a draft batch is not committed (LifecycleSummary.NotEligible).
const (
	// CommitReasonNotDraft: the batch is no longer a draft (discarded, or
	// committed meanwhile).
	CommitReasonNotDraft = "not_draft"
	// CommitReasonLayerPending: batches of the layer have no item type yet
	// (the disguise phrase pool: probe disguise is decided not now,
	// decision 2).
	CommitReasonLayerPending = "layer_pending"
	// CommitReasonNotListed: no active baseline of the model lists the
	// KBF or FC batch.
	CommitReasonNotListed = "not_listed"
	// CommitReasonBaselineNotLogged: the baseline that would list the batch
	// is not logged yet.
	CommitReasonBaselineNotLogged = "baseline_not_logged"
	// CommitReasonNotReviewed: a LINEUP batch has not passed its human spot
	// check.
	CommitReasonNotReviewed = "not_reviewed"
	// CommitReasonNoAuditBaseline: the model of a LINEUP batch has no
	// active baseline its audits would use.
	CommitReasonNoAuditBaseline = "no_audit_baseline"
	// CommitReasonMethodNotLogged: the method version the batch was built
	// under has no method entry.
	CommitReasonMethodNotLogged = "method_not_logged"
	// CommitReasonNoActiveMethod: no method version is active, so the
	// limits to commit the batch under are unknown.
	CommitReasonNoActiveMethod = "no_active_method"
	// CommitReasonTooLarge: the batch_reveal entry that publishes the
	// batch would exceed MaxLogEntryBytes, so the batch could never be
	// revealed.
	CommitReasonTooLarge = "too_large"
)

// widestLogInteger stands in for the numbers of a batch_reveal entry that
// are unknown at commit time (times, log index, uses): 2^53-1, the widest
// integer a canonical log entry holds exactly.
const widestLogInteger = 1<<53 - 1

// errBatchNotReady rolls back a commit or reveal transaction that found the
// batch not eligible or not yet revealable; it is not a failure.
var errBatchNotReady = errors.New("fingerprint: the probe batch is not ready for this step")

// LifecycleSummary is what one RunBatchLifecycle did: the batches it moved
// to each status, the reveals it found blocked by runs not logged yet, and
// the drafts it could not commit, by reason (CommitReason*).
type LifecycleSummary struct {
	Committed      int            `json:"committed"`
	Activated      int            `json:"activated"`
	Retired        int            `json:"retired"`
	Revealed       int            `json:"revealed"`
	BlockedReveals int            `json:"blocked_reveals"`
	NotEligible    map[string]int `json:"not_eligible"`
}

// RunBatchLifecycle moves every probe batch on as far as its state allows
// at now (unix seconds), in this order:
//  1. commit each eligible draft (CommitEligible) with a batch_commit entry
//     and the active method's bank limits;
//  2. retire active batches that reached their max uses or max days;
//  3. activate committed batches, oldest first, while fewer than
//     batch_active_per_layer batches of the same model, layer and listing
//     baseline are active and that baseline is still active; with
//     batch_activate_after_anchor only once a checkpoint covering the
//     commit has a confirmed Rekor anchor. Retirement comes first, so a
//     place it frees is filled in the same run;
//  4. reveal retired batches whose reveal delay has passed, once no run
//     that may still be logged cites them, with a batch_reveal entry
//     carrying the plaintext.
//
// Steps 1 and 3 run only while audits are enabled and the active method
// can be read; retirement and reveal always run, so a promise to reveal
// holds after audits are switched off. A step or batch that fails is
// skipped and the rest go on; the failures are returned together. It
// returns ErrLogNotInitialized before genesis.
func RunBatchLifecycle(ctx context.Context, now int64) (LifecycleSummary, error) {
	summary := LifecycleSummary{NotEligible: map[string]int{}}
	initialized, err := LogInitialized()
	if err != nil {
		return summary, err
	}
	if !initialized {
		return summary, ErrLogNotInitialized
	}
	s := operation_setting.GetFingerprintSetting()
	var failures []error
	// The bank limits of the active method stand in for a batch committed
	// without its own (a 0 limit is treated as 1 below).
	var bank BankSuite
	active, err := model.GetActiveFpMethodVersion()
	if err == nil && active != nil {
		var def MethodDefinition
		if def, err = LoadMethodDefinition(active); err == nil {
			bank = def.Suite.Bank
		}
	}
	if err != nil {
		failures = append(failures, fmt.Errorf("fingerprint: read the active method: %w", err))
	}
	auditSteps := s.Enabled && err == nil

	if auditSteps {
		drafts, err := model.ListFpProbeBatchesByStatus(model.FpBatchStatusDraft, 0)
		if err != nil {
			failures = append(failures, fmt.Errorf("fingerprint: list draft batches: %w", err))
		}
		for _, draft := range drafts {
			if err := ctx.Err(); err != nil {
				return summary, errors.Join(append(failures, err)...)
			}
			committed, reason, err := commitBatch(ctx, draft.BatchId, now)
			switch {
			case err != nil:
				common.SysError(common.LogText("fingerprint batch %s could not be committed", draft.BatchId))
				failures = append(failures, fmt.Errorf("fingerprint: commit batch %s: %w", draft.BatchId, err))
			case committed:
				summary.Committed++
			case reason != "":
				summary.NotEligible[reason]++
			}
		}
	}

	actives, err := model.ListFpProbeBatchesByStatus(model.FpBatchStatusActive, 0)
	if err != nil {
		failures = append(failures, fmt.Errorf("fingerprint: list active batches: %w", err))
	}
	for _, b := range actives {
		maxUses, maxDays := b.MaxUses, b.MaxDays
		if maxUses <= 0 {
			maxUses = bank.MaxUses
		}
		if maxDays <= 0 {
			maxDays = bank.MaxDays
		}
		if b.Uses < max(maxUses, 1) && now-b.ActivatedAt < int64(max(maxDays, 1))*secondsPerDay {
			continue
		}
		moved, err := model.UpdateFpProbeBatchStatus(b.BatchId, model.FpBatchStatusActive, model.FpBatchStatusRetired,
			map[string]any{"retired_at": now})
		if err != nil {
			failures = append(failures, fmt.Errorf("fingerprint: retire batch %s: %w", b.BatchId, err))
			continue
		}
		if moved {
			summary.Retired++
		}
	}

	if auditSteps {
		activated, err := activateBatches(ctx, s, now)
		summary.Activated = activated
		if err != nil {
			failures = append(failures, fmt.Errorf("fingerprint: activate batches: %w", err))
		}
	}

	retired, err := model.ListFpProbeBatchesByStatus(model.FpBatchStatusRetired, 0)
	if err != nil {
		failures = append(failures, fmt.Errorf("fingerprint: list retired batches: %w", err))
	}
	for _, b := range retired {
		if err := ctx.Err(); err != nil {
			return summary, errors.Join(append(failures, err)...)
		}
		delayDays := b.RevealDelayDays
		if delayDays <= 0 {
			delayDays = bank.RevealDelayDays
		}
		if now-b.RetiredAt < int64(max(delayDays, 1))*secondsPerDay {
			continue
		}
		revealed, blocked, err := revealBatch(ctx, b.BatchId, now)
		switch {
		case err != nil:
			common.SysError(common.LogText("fingerprint batch %s could not be revealed", b.BatchId))
			failures = append(failures, fmt.Errorf("fingerprint: reveal batch %s: %w", b.BatchId, err))
		case revealed:
			summary.Revealed++
		case blocked:
			summary.BlockedReveals++
		}
	}

	if summary.Committed+summary.Activated+summary.Retired+summary.Revealed+summary.BlockedReveals > 0 {
		common.SysLog(common.LogText("fingerprint batch lifecycle: committed=%d activated=%d retired=%d revealed=%d blocked_reveals=%d",
			summary.Committed, summary.Activated, summary.Retired, summary.Revealed, summary.BlockedReveals))
	}
	return summary, errors.Join(failures...)
}

// CommitEligible reports whether b, a batch locked and read with its
// content in tx, may be committed now, and under which listing baseline
// (cx B5):
//   - KBF and FC: the newest active baseline of the batch's model whose
//     KBF or FC batch ids list the batch and whose newest revision is
//     logged. A derived baseline (dr §15) lists the batches of the baseline
//     it was derived from, which are then committed under it rather than
//     under FpProbeBatch.BaselineId;
//   - LINEUP: a reviewed batch (reviewed_at > 0) of a model whose audit
//     baseline (auditBaseline) is active and logged;
//   - other layers (the disguise phrase pool) wait for their item type.
//
// In every case the batch must be a draft, never a discarded batch, the
// method version its content names must have a method entry, and the
// batch_reveal entry that will publish its plaintext (with, for FC, the
// listing baseline's reference counts) must fit MaxLogEntryBytes, its
// numbers counted at their widest: a batch whose reveal could not be
// appended is never committed. Reading the content also checks it against
// the batch's Merkle root. ok false comes with a CommitReason* value; err is
// set only when a read fails or the content does not open.
func CommitEligible(tx *gorm.DB, b *model.FpProbeBatch) (listing *model.FpBaseline, ok bool, reason string, err error) {
	if b.Status != model.FpBatchStatusDraft {
		return nil, false, CommitReasonNotDraft, nil
	}
	switch b.Layer {
	case LayerKBF, LayerFC:
		baselines, err := model.ListFpBaselinesByStatusTx(tx, b.ModelKey, []string{model.FpBaselineStatusActive})
		if err != nil {
			return nil, false, "", err
		}
		reason = CommitReasonNotListed
		for i := range baselines {
			ids, err := baselineBatchIDs(&baselines[i], b.Layer)
			if err != nil {
				return nil, false, "", err
			}
			if !slices.Contains(ids, b.BatchId) {
				continue
			}
			reason = CommitReasonBaselineNotLogged
			if baselines[i].LogIndex >= 0 {
				listing = &baselines[i]
				break
			}
		}
	case LayerLineup:
		if b.ReviewedAt <= 0 {
			return nil, false, CommitReasonNotReviewed, nil
		}
		baselines, err := model.ListFpBaselinesByStatusTx(tx, b.ModelKey,
			[]string{model.FpBaselineStatusActive, model.FpBaselineStatusStale})
		if err != nil {
			return nil, false, "", err
		}
		picked := auditBaseline(baselines)
		if picked == nil || picked.Status != model.FpBaselineStatusActive {
			return nil, false, CommitReasonNoAuditBaseline, nil
		}
		reason = CommitReasonBaselineNotLogged
		if picked.LogIndex >= 0 {
			listing = picked
		}
	default:
		return nil, false, CommitReasonLayerPending, nil
	}
	if listing == nil {
		return nil, false, reason, nil
	}
	content, err := OpenBatch(b)
	if err != nil {
		return nil, false, "", err
	}
	method, err := model.GetLatestFpLogEntry(tx, model.FpLogEntryFilter{Type: string(LogEntryMethod), Subject: "method:" + content.MethodVersion}, 0)
	if err != nil {
		return nil, false, "", err
	}
	if method == nil {
		return nil, false, CommitReasonMethodNotLogged, nil
	}
	var reference json.RawMessage
	if b.Layer == LayerFC {
		if reference, err = revealReference(listing, content); err != nil {
			return nil, false, "", err
		}
	}
	size, err := revealEntryBytes(b, content, reference)
	if err != nil {
		return nil, false, "", err
	}
	if size > MaxLogEntryBytes {
		return nil, false, CommitReasonTooLarge, nil
	}
	return listing, true, "", nil
}

// revealEntryBytes is the length of the batch_reveal entry that would
// publish content, the plaintext of batch b, with reference (an FC
// batch's reference counts, nil for the other layers) and every log
// integer at its widest. A batch is committed only when it is at most
// MaxLogEntryBytes, so that its reveal can always be appended.
func revealEntryBytes(b *model.FpProbeBatch, content BatchContent, reference json.RawMessage) (int, error) {
	plain, err := CanonicalJSON(content)
	if err != nil {
		return 0, err
	}
	reveal := BatchRevealBody{BatchID: b.BatchId, CommitLogIndex: widestLogInteger, MerkleRoot: b.MerkleRoot,
		ActivatedAt: widestLogInteger, RetiredAt: widestLogInteger, Uses: widestLogInteger, Content: json.RawMessage(plain), Reference: reference}
	entry, err := CanonicalJSON(LogEnvelope{Schema: LogEntrySchemaV1, Type: LogEntryBatchReveal, Time: widestLogInteger, Body: reveal})
	if err != nil {
		return 0, err
	}
	return len(entry), nil
}

// commitBatch commits the draft batch batchID at now (dt §8 step 1). In one
// transaction it locks the row, checks CommitEligible, opens the content
// again, appends the batch_commit entry naming the listing baseline and its
// newest logged entry with the active method's bank limits, and writes the
// commit and those limits back to the row. It reports whether it committed
// the batch, or why the batch is not eligible; a batch that is no longer a
// draft gives neither.
func commitBatch(ctx context.Context, batchID string, now int64) (bool, string, error) {
	var batch *model.FpProbeBatch
	var limits BankSuite
	var reason string
	_, appended, err := AppendForSubject(ctx,
		func(tx *gorm.DB) (bool, int64, error) {
			locked, err := model.LockFpProbeBatch(tx, batchID)
			if err != nil {
				return false, 0, err
			}
			batch = locked
			return locked.Status != model.FpBatchStatusDraft, locked.CommitLogIndex, nil
		},
		func(tx *gorm.DB) (LogAppend, error) {
			listing, ok, why, err := CommitEligible(tx, batch)
			if err != nil {
				return LogAppend{}, err
			}
			if !ok {
				reason = why
				return LogAppend{}, errBatchNotReady
			}
			method, err := model.GetActiveFpMethodVersionTx(tx)
			if err != nil {
				return LogAppend{}, err
			}
			if method == nil {
				reason = CommitReasonNoActiveMethod
				return LogAppend{}, errBatchNotReady
			}
			def, err := LoadMethodDefinition(method)
			if err != nil {
				return LogAppend{}, err
			}
			limits = def.Suite.Bank
			content, err := OpenBatch(batch)
			if err != nil {
				return LogAppend{}, err
			}
			baselineEntry, err := model.GetLatestFpLogEntry(tx,
				model.FpLogEntryFilter{Type: string(LogEntryBaseline), Subject: baselineSubject(listing.Id)}, 0)
			if err != nil {
				return LogAppend{}, err
			}
			if baselineEntry == nil {
				return LogAppend{}, fmt.Errorf("fingerprint: baseline %d is marked logged but has no baseline entry", listing.Id)
			}
			return LogAppend{
				Type: LogEntryBatchCommit,
				Body: BatchCommitBody{
					BatchID:          batch.BatchId,
					Layer:            batch.Layer,
					Model:            batch.ModelKey,
					BaselineID:       listing.Id,
					BaselineLogIndex: baselineEntry.LogIndex,
					MethodVersion:    content.MethodVersion,
					ItemCount:        batch.ItemCount,
					MerkleRoot:       batch.MerkleRoot,
					Leaf:             limits.Leaf,
					Tree:             limits.Tree,
					MaxUses:          limits.MaxUses,
					MaxDays:          limits.MaxDays,
					RevealDelayDays:  limits.RevealDelayDays,
				},
				ModelKey: batch.ModelKey,
				Subject:  batchSubject(batch.BatchId),
			}, nil
		},
		func(tx *gorm.DB, e AppendedEntry) error {
			moved, err := model.UpdateFpProbeBatchStatusTx(tx, batchID, model.FpBatchStatusDraft, model.FpBatchStatusCommitted, map[string]any{
				"committed_at":      now,
				"commit_log_index":  e.Index,
				"max_uses":          limits.MaxUses,
				"max_days":          limits.MaxDays,
				"reveal_delay_days": limits.RevealDelayDays,
			})
			if err == nil && !moved {
				err = fmt.Errorf("fingerprint: batch %s left the draft status during its commit", batchID)
			}
			return err
		})
	if errors.Is(err, errBatchNotReady) {
		return false, reason, nil
	}
	return appended, "", err
}

// activateBatches activates committed batches at now (dt §8 step 2) and
// returns how many. It goes through them oldest first and activates one
// while fewer than batch_active_per_layer batches of its model and layer
// that its listing baseline lists (for LINEUP: of its model) are active,
// and only while that baseline, named by its batch_commit entry, is still
// active. Batches are activated one by one rather than all at once, since
// a batch's max days count from its activation. With
// batch_activate_after_anchor a batch waits until a confirmed Rekor anchor
// covers its commit entry, so the commitment is externally timestamped
// before any audit uses it.
func activateBatches(ctx context.Context, s *operation_setting.FingerprintSetting, now int64) (int, error) {
	committed, err := model.ListFpProbeBatchesByStatus(model.FpBatchStatusCommitted, 0)
	if err != nil || len(committed) == 0 {
		return 0, err
	}
	anchoredSize := int64(0)
	if s.BatchActivateAfterAnchor {
		anchor, err := model.GetLatestConfirmedFpAnchor(model.FpAnchorKindRekor)
		if err != nil {
			return 0, err
		}
		if anchor != nil {
			anchoredSize = anchor.CheckpointSize
		}
	}
	type activeGroup struct {
		modelKey, layer string
		baselineID      int64
	}
	activeCounts := map[activeGroup]int64{}
	listings := map[int64]*model.FpBaseline{}
	activated := 0
	for _, b := range committed {
		if err := ctx.Err(); err != nil {
			return activated, err
		}
		// A checkpoint of size n covers the entries 0..n-1.
		if s.BatchActivateAfterAnchor && anchoredSize <= b.CommitLogIndex {
			continue
		}
		commit, err := batchCommitBody(model.DB, b.BatchId)
		if err != nil {
			return activated, err
		}
		listing, ok := listings[commit.BaselineID]
		if !ok {
			listing, err = model.GetFpBaseline(commit.BaselineID)
			if err != nil {
				return activated, err
			}
			listings[commit.BaselineID] = listing
		}
		if listing.Status != model.FpBaselineStatusActive {
			continue
		}
		// LINEUP batches are counted per model, whichever baseline their
		// commit names; KBF and FC batches per listing baseline.
		group := activeGroup{modelKey: b.ModelKey, layer: b.Layer}
		if b.Layer != LayerLineup {
			group.baselineID = listing.Id
		}
		count, ok := activeCounts[group]
		if !ok {
			var ids []string // nil counts every LINEUP batch of the model
			if b.Layer != LayerLineup {
				if ids, err = baselineBatchIDs(listing, b.Layer); err != nil {
					return activated, err
				}
			}
			if count, err = model.CountActiveFpProbeBatches(b.ModelKey, b.Layer, ids); err != nil {
				return activated, err
			}
		}
		if count < int64(s.BatchActivePerLayer) {
			moved, err := model.UpdateFpProbeBatchStatus(b.BatchId, model.FpBatchStatusCommitted, model.FpBatchStatusActive,
				map[string]any{"activated_at": now})
			if err != nil {
				return activated, err
			}
			if moved {
				count++
				activated++
			}
		}
		activeCounts[group] = count
	}
	return activated, nil
}

// revealBatch reveals the retired batch batchID at now (dt §8 step 4). In
// one transaction it locks the row and counts the runs that cite the batch
// and may still be logged (model.CountUnloggedFpRunsUsingBatchTx); with
// none, it opens the content, appends the batch_reveal entry with the
// plaintext and, for an FC batch, the reference counts of its questions
// from the listing baseline of its commit, and stores the plaintext in the
// row. It reports whether it revealed the batch, or whether runs not logged
// yet block the reveal.
func revealBatch(ctx context.Context, batchID string, now int64) (revealed, blocked bool, err error) {
	var batch *model.FpProbeBatch
	var plain []byte
	_, appended, err := AppendForSubject(ctx,
		func(tx *gorm.DB) (bool, int64, error) {
			locked, err := model.LockFpProbeBatch(tx, batchID)
			if err != nil {
				return false, 0, err
			}
			batch = locked
			return locked.Status != model.FpBatchStatusRetired, locked.RevealLogIndex, nil
		},
		func(tx *gorm.DB) (LogAppend, error) {
			unlogged, err := model.CountUnloggedFpRunsUsingBatchTx(tx, batchID)
			if err != nil {
				return LogAppend{}, err
			}
			if unlogged > 0 {
				return LogAppend{}, errBatchNotReady
			}
			content, err := OpenBatch(batch)
			if err != nil {
				return LogAppend{}, err
			}
			if plain, err = CanonicalJSON(content); err != nil {
				return LogAppend{}, err
			}
			body := BatchRevealBody{
				BatchID:        batch.BatchId,
				CommitLogIndex: batch.CommitLogIndex,
				MerkleRoot:     batch.MerkleRoot,
				ActivatedAt:    batch.ActivatedAt,
				RetiredAt:      batch.RetiredAt,
				Uses:           batch.Uses,
				Content:        json.RawMessage(plain),
			}
			if batch.Layer == LayerFC {
				commit, err := batchCommitBody(tx, batchID)
				if err != nil {
					return LogAppend{}, err
				}
				// The listing baseline's row is kept when it is superseded.
				listing, err := model.GetFpBaselineTx(tx, commit.BaselineID)
				if err != nil {
					return LogAppend{}, err
				}
				if body.Reference, err = revealReference(listing, content); err != nil {
					return LogAppend{}, err
				}
			}
			return LogAppend{Type: LogEntryBatchReveal, Body: body, ModelKey: batch.ModelKey, Subject: batchSubject(batchID)}, nil
		},
		func(tx *gorm.DB, e AppendedEntry) error {
			moved, err := model.UpdateFpProbeBatchStatusTx(tx, batchID, model.FpBatchStatusRetired, model.FpBatchStatusRevealed, map[string]any{
				"content":           string(plain),
				"content_encrypted": false,
				"revealed_at":       now,
				"reveal_log_index":  e.Index,
			})
			if err == nil && !moved {
				err = fmt.Errorf("fingerprint: batch %s left the retired status during its reveal", batchID)
			}
			return err
		})
	if errors.Is(err, errBatchNotReady) {
		return false, true, nil
	}
	return appended, false, err
}

// IncrementFpProbeBatchUses counts one use of the active batch batchID in
// tx, the start transaction of an e2e or confirm run (channel and drift runs
// reserve no use). The batch's committed max uses apply, or the active
// method's when the batch was committed without them. It reports false when
// the batch is used up or no longer active, for example because a
// concurrent run took its last use; the runner then picks another batch.
func IncrementFpProbeBatchUses(tx *gorm.DB, batchID string) (bool, error) {
	method, err := model.GetActiveFpMethodVersionTx(tx)
	if err != nil {
		return false, err
	}
	if method == nil {
		return false, errors.New("fingerprint: no method version is active")
	}
	def, err := LoadMethodDefinition(method)
	if err != nil {
		return false, err
	}
	return model.IncrementFpProbeBatchUses(tx, batchID, max(def.Suite.Bank.MaxUses, 1))
}

// DiscardDraftBatches moves the draft batches of the baseline and layer to
// discarded in tx (dt §8.1) and returns how many it moved: a baseline
// rebuild (dr §15) replaces them, so they are never committed and never
// public. Their rows stay for the run that made them; batches past draft
// are left alone. No log entry is written, since a draft was never public.
func DiscardDraftBatches(tx *gorm.DB, baselineID int64, layer string) (int, error) {
	if baselineID <= 0 || layer == "" {
		return 0, errors.New("fingerprint: discarding draft batches needs a baseline and a layer")
	}
	ids, err := model.ListFpProbeBatchIDsTx(tx, model.FpProbeBatchFilter{BaselineID: baselineID, Layer: layer, Status: model.FpBatchStatusDraft})
	if err != nil {
		return 0, err
	}
	discarded := 0
	for _, id := range ids {
		moved, err := model.DiscardFpDraftBatch(tx, id)
		if err != nil {
			return discarded, err
		}
		if moved {
			discarded++
		}
	}
	return discarded, nil
}

// auditBaseline is the baseline the audits of a model use among its active
// and stale baselines (dr §5.2): the newest official baseline, fresh or
// stale, whenever there is one, otherwise the newest OpenRouter baseline;
// nil when there is neither.
func auditBaseline(candidates []model.FpBaseline) *model.FpBaseline {
	var picked *model.FpBaseline
	for i := range candidates {
		b := &candidates[i]
		if b.Status != model.FpBaselineStatusActive && b.Status != model.FpBaselineStatusStale {
			continue
		}
		switch b.SourceType {
		case SourceTypeOfficial:
			if picked == nil || picked.SourceType != SourceTypeOfficial || b.Id > picked.Id {
				picked = b
			}
		case SourceTypeOpenRouter:
			if picked == nil || picked.SourceType == SourceTypeOpenRouter && b.Id > picked.Id {
				picked = b
			}
		}
	}
	return picked
}

// revealReference is the Reference of the batch_reveal entry of an FC
// batch: the reference counts of the batch's questions in the FC
// fingerprint of listing, the baseline its batch_commit entry names.
func revealReference(listing *model.FpBaseline, content BatchContent) (json.RawMessage, error) {
	var data BaselineData
	if err := common.UnmarshalJsonStr(string(listing.Data), &data); err != nil {
		return nil, fmt.Errorf("fingerprint: decode baseline %d: %w", listing.Id, err)
	}
	if data.FC == nil {
		return nil, fmt.Errorf("fingerprint: baseline %d, which lists FC batch %s, has no FC fingerprint", listing.Id, content.BatchID)
	}
	questions, err := content.FCQuestions()
	if err != nil {
		return nil, err
	}
	reference := make(map[string][]int, len(questions))
	for _, q := range questions {
		if counts, ok := data.FC.Counts[q.ID]; ok {
			reference[q.ID] = counts
		}
	}
	return common.Marshal(reference)
}

// baselineBatchIDs are the batch ids of layer (KBF or FC) that baseline b
// lists in its data: the batches its audits draw from. A layer the
// baseline does not have lists none.
func baselineBatchIDs(b *model.FpBaseline, layer string) ([]string, error) {
	var data BaselineData
	if err := common.UnmarshalJsonStr(string(b.Data), &data); err != nil {
		return nil, fmt.Errorf("fingerprint: decode baseline %d: %w", b.Id, err)
	}
	ids := []string{}
	switch {
	case layer == LayerKBF && data.KBF != nil:
		ids = append(ids, data.KBF.BatchIDs...)
	case layer == LayerFC && data.FC != nil:
		ids = append(ids, data.FC.BatchIDs...)
	}
	return ids, nil
}

// batchCommitBody is the body of the batch_commit entry of batchID, read
// with db (DB or a transaction).
func batchCommitBody(db *gorm.DB, batchID string) (BatchCommitBody, error) {
	entry, err := model.GetLatestFpLogEntry(db, model.FpLogEntryFilter{Type: string(LogEntryBatchCommit), Subject: batchSubject(batchID)}, 0)
	if err != nil {
		return BatchCommitBody{}, err
	}
	if entry == nil {
		return BatchCommitBody{}, fmt.Errorf("fingerprint: batch %s has no batch_commit entry", batchID)
	}
	var envelope struct {
		Body BatchCommitBody `json:"body"`
	}
	if err := common.UnmarshalJsonStr(string(entry.CanonicalJSON), &envelope); err != nil {
		return BatchCommitBody{}, fmt.Errorf("fingerprint: decode log entry %d: %w", entry.LogIndex, err)
	}
	return envelope.Body, nil
}

func batchSubject(batchID string) string {
	return "batch:" + batchID
}
