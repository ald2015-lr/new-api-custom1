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
	"crypto/rand"
	"encoding/hex"
	"fmt"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"gorm.io/gorm"
)

var (
	ErrLogAlreadyInitialized = common.NewMessage("The transparency log is already initialized")
	errLogNeedsEnabled       = common.NewMessage("Model fingerprint audits must be enabled before the transparency log is initialized")
)

// LogInitResult is what InitLog made.
type LogInitResult struct {
	Origin      string      `json:"origin"`
	TreeSize    int64       `json:"tree_size"`
	RootHash    string      `json:"root_hash"`
	LogVKey     string      `json:"log_vkey"`
	AnchorKeyID string      `json:"anchor_key_id"`
	Backfilled  LogBackfill `json:"backfilled"`
}

// LogBackfill counts the entries genesis (or a later reconciliation) added
// for rows activated before the log could record them.
type LogBackfill struct {
	Methods   int `json:"methods"`
	Baselines int `json:"baselines"`
	Evals     int `json:"evals"`
}

// InitLog creates the transparency log (genesis). It needs audits enabled,
// the log signing key (its name becomes the log origin), the anchor key and
// the data key. In one transaction it creates the log state with a new
// sealed channel-label key, appends the keys entry at index 0 and backfills
// the method versions in use (the active one, those of active baselines
// and those their data and batches were made under), the active baselines
// and their calibration evaluations,
// writing each index back. After commit it logs what was activated during
// genesis and signs the first checkpoint.
func InitLog(ctx context.Context) (LogInitResult, error) {
	s := operation_setting.GetFingerprintSetting()
	if !s.Enabled {
		return LogInitResult{}, errLogNeedsEnabled
	}
	signer, err := LoadLogSigner(false)
	if err != nil {
		return LogInitResult{}, err
	}
	if signer == nil {
		return LogInitResult{}, ErrLogSignerMissing
	}
	anchor, err := LoadAnchorSigner()
	if err != nil {
		return LogInitResult{}, err
	}
	if anchor == nil {
		return LogInitResult{}, ErrAnchorKeyMissing
	}
	if _, err := DataKey(); err != nil {
		return LogInitResult{}, err
	}
	existing, err := model.GetFpLogState(model.DB)
	if err != nil {
		return LogInitResult{}, err
	}
	if existing != nil {
		return LogInitResult{}, ErrLogAlreadyInitialized
	}
	labelKey := make([]byte, 32)
	if _, err := rand.Read(labelKey); err != nil {
		return LogInitResult{}, err
	}
	sealedLabelKey, err := Seal(labelKey)
	if err != nil {
		return LogInitResult{}, err
	}
	commitment := labelKeyCommitment(labelKey)
	keys := LogKeysBody{
		Origin:             signer.Origin,
		LogVerifierKeys:    []string{signer.VKey},
		AnchorKeys:         []AnchorKey{anchor.publicKey()},
		Change:             LogKeysGenesis,
		LabelScheme:        LogLabelScheme,
		LabelKeyCommitment: commitment,
		OTSCalendars:       s.OTSCalendars(),
	}
	if s.LogRekorURL != "" {
		keys.Rekor = &RekorTarget{URL: s.LogRekorURL, LogID: s.LogRekorLogID}
	}

	result := LogInitResult{Origin: signer.Origin, LogVKey: signer.VKey, AnchorKeyID: anchor.KeyID}
	err = model.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		created, err := model.CreateFpLogState(tx, &model.FpLogState{
			Origin:             signer.Origin,
			LabelKeyEnc:        sealedLabelKey,
			LabelKeyCommitment: commitment,
			CreatedAt:          CurrentDeps().Now().Unix(),
		})
		if err != nil {
			return err
		}
		if !created {
			return ErrLogAlreadyInitialized
		}
		if _, err := AppendLogEntryTx(tx, LogAppend{Type: LogEntryKeys, Body: keys, Subject: "keys:" + LogKeysGenesis}); err != nil {
			return err
		}
		// No other appender proceeds before this commits (it finds no log
		// state), so writing indexes back onto existing rows after taking
		// the log state cannot deadlock.
		versions, err := model.ListFpMethodVersionsTx(tx, true)
		if err != nil {
			return err
		}
		baselines, err := model.ListActiveFpBaselinesTx(tx, true)
		if err != nil {
			return err
		}
		inUse := map[string]bool{}
		for i := range baselines {
			built, err := baselineBuiltMethodVersion(&baselines[i])
			if err != nil {
				return err
			}
			inUse[baselines[i].MethodVersion], inUse[built] = true, true
		}
		for _, v := range versions {
			if v.Status != model.FpMethodStatusActive && !inUse[v.Version] {
				continue
			}
			if _, err := logMethodVersionTx(tx, v.Version); err != nil {
				return err
			}
			result.Backfilled.Methods++
		}
		// All baselines first, then all their calibration evaluations.
		methodLogIndexes := make([]int64, len(baselines))
		for i := range baselines {
			method, err := logBaselineEntryTx(tx, &baselines[i])
			if err != nil {
				return err
			}
			methodLogIndexes[i] = method.LogIndex
			result.Backfilled.Baselines++
		}
		for i := range baselines {
			results, err := model.LockFpEvalResults(tx, baselines[i].Id)
			if err != nil {
				return err
			}
			evals, err := logCalibrationEvalsTx(tx, &baselines[i], methodLogIndexes[i], results)
			if err != nil {
				return err
			}
			result.Backfilled.Evals += evals
		}
		return nil
	})
	if err != nil {
		return LogInitResult{}, err
	}
	logInitializedCache.Store(nil)
	auditTaskCache.Lock()
	delete(auditTaskCache.entries, logTaskCacheKey)
	auditTaskCache.Unlock()

	// The log exists from here on. Logging late activations and signing
	// the first checkpoint run again at every checkpoint task (and logging
	// at every activation), so their failures are reported, not returned: a
	// retried genesis would only be refused as already initialized.
	late, err := ReconcileLog(ctx)
	if err != nil {
		common.SysError(common.LogText("fingerprint log genesis: rows activated during genesis are not logged yet: %s", err.Error()))
	}
	result.Backfilled.Methods += late.Methods
	result.Backfilled.Baselines += late.Baselines
	result.Backfilled.Evals += late.Evals
	size, root, err := LogTreeHead()
	if err != nil {
		return LogInitResult{}, err
	}
	result.TreeSize, result.RootHash = size, hex.EncodeToString(root[:])
	if _, err := SignCheckpoint(ctx); err != nil {
		common.SysError(common.LogText("fingerprint log genesis: the first checkpoint was not signed: %s", err.Error()))
	}
	return result, nil
}

// ReconcileLog logs the active method version and the active baselines
// that are still unlogged once the log exists: rows whose activation
// committed while genesis ran, and so saw no log. It does nothing before
// genesis.
func ReconcileLog(ctx context.Context) (LogBackfill, error) {
	var done LogBackfill
	initialized, err := LogInitialized()
	if err != nil || !initialized {
		return done, err
	}
	active, err := model.GetActiveFpMethodVersion()
	if err != nil {
		return done, err
	}
	if active != nil && active.LogIndex < 0 {
		logged := false
		err := retryLogTx(ctx, func(tx *gorm.DB) error {
			v, err := model.LockFpMethodVersion(tx, active.Version)
			if err != nil || v == nil || v.LogIndex >= 0 {
				return err
			}
			_, err = logMethodVersionTx(tx, v.Version)
			logged = err == nil
			return err
		})
		if err != nil {
			return done, err
		}
		if logged {
			done.Methods++
		}
	}
	baselines, err := model.ListActiveFpBaselinesTx(model.DB, false)
	if err != nil {
		return done, err
	}
	for _, b := range baselines {
		if b.LogIndex >= 0 {
			continue
		}
		evals, logged := 0, false
		err := retryLogTx(ctx, func(tx *gorm.DB) error {
			locked, err := model.LockFpBaseline(tx, b.Id)
			if err != nil || locked.Status != model.FpBaselineStatusActive || locked.LogIndex >= 0 {
				return err
			}
			evals, err = logBaselineTx(tx, locked)
			logged = err == nil
			return err
		})
		if err != nil {
			return done, err
		}
		if logged {
			done.Baselines++
			done.Evals += evals
		}
	}
	return done, nil
}

// logActivatedBaselineTx is the activation hook of a baseline
// (model.ActivateFpBaselineTx): once the log exists, the baseline is logged
// in its activation transaction, or the activation fails.
func logActivatedBaselineTx(tx *gorm.DB, b *model.FpBaseline) error {
	state, err := model.GetFpLogState(tx)
	if err != nil || state == nil {
		return err
	}
	_, err = logBaselineTx(tx, b)
	return err
}

// logBaselineTx appends the baseline entry of b, an active baseline locked
// by the caller, and then one eval entry per unlogged calibration result of
// it, writing each index back; its method version is logged first when it
// is not yet. It returns the number of eval entries. Lock order: the
// baseline, its evaluation results, its method versions (older first), the
// log state.
func logBaselineTx(tx *gorm.DB, b *model.FpBaseline) (int, error) {
	results, err := model.LockFpEvalResults(tx, b.Id)
	if err != nil {
		return 0, err
	}
	method, err := logBaselineEntryTx(tx, b)
	if err != nil {
		return 0, err
	}
	return logCalibrationEvalsTx(tx, b, method.LogIndex, results)
}

// logBaselineEntryTx appends the baseline entry of b, an active baseline
// locked by the caller, and writes its index back, logging its method
// version first when it is not yet; it returns that method version. The
// version its data and batches were made under is logged before when it
// differs (baselineBuiltMethodVersion), older version first.
func logBaselineEntryTx(tx *gorm.DB, b *model.FpBaseline) (*model.FpMethodVersion, error) {
	built, err := baselineBuiltMethodVersion(b)
	if err != nil {
		return nil, err
	}
	if built != "" && built != b.MethodVersion {
		if _, err := logMethodVersionTx(tx, built); err != nil {
			return nil, err
		}
	}
	method, err := logMethodVersionTx(tx, b.MethodVersion)
	if err != nil {
		return nil, err
	}
	superseded, err := model.GetLatestLoggedFpBaseline(tx, b.ModelKey, b.SourceType, b.Id)
	if err != nil {
		return nil, err
	}
	supersedes := model.FpLogIndexNone
	if superseded != nil {
		supersedes = superseded.LogIndex
	}
	a, err := newBaselineAppend(b, method, method.LogIndex, supersedes)
	if err != nil {
		return nil, err
	}
	entry, err := AppendLogEntryTx(tx, a)
	if err != nil {
		return nil, err
	}
	if err := model.SetFpLogIndex(tx, &model.FpBaseline{}, b.Id, entry.Index); err != nil {
		return nil, err
	}
	b.LogIndex = entry.Index
	return method, nil
}

// baselineBuiltMethodVersion is the method version b's data and batches
// were made under (BaselineData.MethodVersion, "" when it states none). It
// is the row's version, except for a derived baseline (dr §15), which takes
// the active version while keeping its registration's data and batches:
// committing those batches needs a method entry of the version their
// content names (dt §8), so the log records that version as well.
func baselineBuiltMethodVersion(b *model.FpBaseline) (string, error) {
	var data struct {
		MethodVersion string `json:"method_version"`
	}
	if err := common.UnmarshalJsonStr(string(b.Data), &data); err != nil {
		return "", fmt.Errorf("fingerprint: decode baseline %d: %w", b.Id, err)
	}
	return data.MethodVersion, nil
}

// logCalibrationEvalsTx appends one eval entry per unlogged calibration
// result among results, the locked evaluation results of b, whose baseline
// entry is logged, and writes each index back. Imported results are left
// to their import. It returns the number of entries.
func logCalibrationEvalsTx(tx *gorm.DB, b *model.FpBaseline, methodLogIndex int64, results []model.FpEvalResult) (int, error) {
	evals := 0
	for i := range results {
		r := &results[i]
		if r.LogIndex >= 0 {
			continue
		}
		var detail struct {
			Source string `json:"source"`
		}
		if r.Detail != "" {
			if err := common.UnmarshalJsonStr(r.Detail, &detail); err != nil {
				return 0, fmt.Errorf("fingerprint: decode evaluation result %d: %w", r.Id, err)
			}
		}
		// Imported evaluations are logged by their import.
		if detail.Source != "" && detail.Source != EvalSourceCalibration {
			continue
		}
		a, err := newCalibrationEvalAppend(r, b.ModelKey, methodLogIndex, b.LogIndex)
		if err != nil {
			return 0, err
		}
		evalEntry, err := AppendLogEntryTx(tx, a)
		if err != nil {
			return 0, err
		}
		if err := model.SetFpLogIndex(tx, &model.FpEvalResult{}, r.Id, evalEntry.Index); err != nil {
			return 0, err
		}
		evals++
	}
	return evals, nil
}

// logMethodVersionTx returns the method version named name, locked, with
// its log index, appending its method entry first (and writing the index
// back) when it is not logged yet.
func logMethodVersionTx(tx *gorm.DB, name string) (*model.FpMethodVersion, error) {
	v, err := model.LockFpMethodVersion(tx, name)
	if err != nil {
		return nil, err
	}
	if v == nil {
		return nil, fmt.Errorf("fingerprint: method version %s does not exist", name)
	}
	if v.LogIndex >= 0 {
		return v, nil
	}
	versions, err := model.ListFpMethodVersionsTx(tx, false)
	if err != nil {
		return nil, err
	}
	a, err := newMethodAppend(v, supersededMethodVersion(versions, v.Id))
	if err != nil {
		return nil, err
	}
	entry, err := AppendLogEntryTx(tx, a)
	if err != nil {
		return nil, err
	}
	if err := model.SetFpLogIndex(tx, &model.FpMethodVersion{}, v.Id, entry.Index); err != nil {
		return nil, err
	}
	v.LogIndex = entry.Index
	return v, nil
}

// supersededMethodVersion is the version a new version with row id
// replaced: each activation inserts a row and supersedes the active one, so
// it is the version of the largest id below id ("" for the first).
func supersededMethodVersion(versions []model.FpMethodVersion, id int64) string {
	name, best := "", int64(0)
	for _, v := range versions {
		if v.Id < id && v.Id > best {
			name, best = v.Version, v.Id
		}
	}
	return name
}
