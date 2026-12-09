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
package model

import (
	"errors"
	"maps"
	"slices"

	"gorm.io/gorm"
)

// Filler corpora of the audits: sealed everyday requests that a run mixes
// among its probes and whose answers it discards. A corpus row holds the
// counts and the cursor; each item is a row of its own in fp_filler_items,
// sealed with the data key, so no statement ever carries a whole corpus.
// The tables follow the rules of fingerprint.go.

// Statuses of a filler corpus, in lifecycle order: a draft waits for root's
// spot check, which activates or discards it; an active corpus is retired
// by root or when it is used up. Only an active corpus gives items.
const (
	FpFillerStatusDraft     = "draft"
	FpFillerStatusActive    = "active"
	FpFillerStatusRetired   = "retired"
	FpFillerStatusDiscarded = "discarded"
)

// FpRunKindFillerPool is the kind of the run that generates a filler corpus;
// it is charged to the registration pool on its own line.
const FpRunKindFillerPool = "filler_pool"

// Budget lines of the fillers: the filler requests of an audit, booked in
// the e2e pool next to the run's own line, and the generation of a corpus,
// booked in the registration pool.
const (
	FpBudgetLineFiller     = "filler"
	FpBudgetLineFillerPool = "filler_pool"
)

// fpFillerItemBatch is how many items one INSERT writes: far below MySQL
// 5.7's 4 MiB packet even with 2000-rune CJK items.
const fpFillerItemBatch = 100

// fpFillerDigestChunk bounds the digests one lookup binds.
const fpFillerDigestChunk = 500

// FpFillerCorpus is one filler corpus. NextIndex is the first item not yet
// reserved: items are taken in idx order, each at most once. Languages is
// the JSON of the plan's language shares, stored as text: up to 16 shares
// of any precision pass the plan's checks, and their JSON can be longer
// than a varchar(255), which MySQL and PostgreSQL refuse to store.
type FpFillerCorpus struct {
	Id          int64  `json:"id" gorm:"primaryKey;autoIncrement"`
	CorpusId    string `json:"corpus_id" gorm:"type:varchar(32);not null;default:'';uniqueIndex:idx_fp_filler_corpora_corpus_id"`
	Status      string `json:"status" gorm:"type:varchar(16);not null;default:'';index:idx_fp_filler_corpora_status"`
	RunId       int64  `json:"run_id" gorm:"type:bigint;not null;default:0"`
	ReferenceId int64  `json:"reference_id" gorm:"type:bigint;not null;default:0"`
	ItemCount   int    `json:"item_count" gorm:"not null;default:0"`
	NextIndex   int    `json:"next_index" gorm:"not null;default:0"`
	Languages   string `json:"languages" gorm:"type:text"`
	CreatedAt   int64  `json:"created_at" gorm:"type:bigint;not null;default:0"`
	ReviewedAt  int64  `json:"reviewed_at" gorm:"type:bigint;not null;default:0"`
	ActivatedAt int64  `json:"activated_at" gorm:"type:bigint;not null;default:0"`
	RetiredAt   int64  `json:"retired_at" gorm:"type:bigint;not null;default:0"`
	ReviewedBy  int    `json:"reviewed_by" gorm:"not null;default:0"`
}

func (FpFillerCorpus) TableName() string { return "fp_filler_corpora" }

// FpFillerItem is one sealed item of a corpus: Content is the secretbox of
// its JSON, Digest the keyed digest of its normalized text that keeps
// corpora free of duplicates.
type FpFillerItem struct {
	Id       int64  `json:"id" gorm:"primaryKey;autoIncrement"`
	CorpusId string `json:"corpus_id" gorm:"type:varchar(32);not null;default:'';uniqueIndex:idx_fp_filler_items_key,priority:1"`
	Idx      int    `json:"idx" gorm:"not null;default:0;uniqueIndex:idx_fp_filler_items_key,priority:2"`
	Digest   string `json:"digest" gorm:"type:varchar(16);not null;default:'';index:idx_fp_filler_items_digest"`
	Content  string `json:"-" gorm:"type:text"`
}

func (FpFillerItem) TableName() string { return "fp_filler_items" }

// CreateFpFillerCorpusTx inserts a corpus row.
func CreateFpFillerCorpusTx(tx *gorm.DB, c *FpFillerCorpus) error {
	if c.CorpusId == "" || c.Status == "" {
		return errors.New("fp_filler_corpora: corpus_id and status are required")
	}
	return tx.Create(c).Error
}

// InsertFpFillerItemsTx inserts the items of a corpus in batches of 100.
func InsertFpFillerItemsTx(tx *gorm.DB, items []FpFillerItem) error {
	if len(items) == 0 {
		return nil
	}
	return tx.CreateInBatches(items, fpFillerItemBatch).Error
}

// ListFpFillerCorpora returns every corpus row by id.
func ListFpFillerCorpora() ([]FpFillerCorpus, error) {
	rows := []FpFillerCorpus{}
	err := DB.Order("id").Find(&rows).Error
	return rows, err
}

// GetFpFillerCorpus returns the corpus corpusID, or gorm.ErrRecordNotFound.
// The id is compared exactly, whatever the collation.
func GetFpFillerCorpus(corpusID string) (*FpFillerCorpus, error) {
	var c FpFillerCorpus
	if err := DB.Where("corpus_id = ?", corpusID).First(&c).Error; err != nil {
		return nil, err
	}
	if c.CorpusId != corpusID {
		return nil, gorm.ErrRecordNotFound
	}
	return &c, nil
}

// ListActiveFpFillerCorporaTx returns the active corpora by id, used up or
// not, read without a lock: a run start locks the ones it takes from
// (LockFpFillerCorpusTx) and takes their items with a conditional update.
func ListActiveFpFillerCorporaTx(tx *gorm.DB) ([]FpFillerCorpus, error) {
	rows := []FpFillerCorpus{}
	err := tx.Where("status = ?", FpFillerStatusActive).Order("id").Find(&rows).Error
	return rows, err
}

// LockFpFillerCorpusTx returns the corpus row id locked until tx ends. In
// the lock order a corpus row comes after the probe batch rows and before
// the budget day rows; callers lock several corpora in ascending id order.
// fp_filler_items rows are never locked.
func LockFpFillerCorpusTx(tx *gorm.DB, id int64) (*FpFillerCorpus, error) {
	var c FpFillerCorpus
	if err := lockForUpdate(tx).Where("id = ?", id).First(&c).Error; err != nil {
		return nil, err
	}
	return &c, nil
}

// TakeFpFillerItemsTx moves the cursor of the active corpus id from
// expectNext to expectNext+n, and reports false when it was not at
// expectNext (another start took items in between) or the corpus is no
// longer active: the caller retries later.
func TakeFpFillerItemsTx(tx *gorm.DB, id int64, expectNext, n int) (bool, error) {
	if n <= 0 {
		return false, errors.New("fp_filler_corpora: a take needs at least one item")
	}
	result := tx.Model(&FpFillerCorpus{}).
		Where("id = ? AND next_index = ? AND status = ? AND next_index + ? <= item_count", id, expectNext, FpFillerStatusActive, n).
		Update("next_index", gorm.Expr("next_index + ?", n))
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected == 1, nil
}

// LoadFpFillerItems returns the items idxs of corpus corpusID that still
// exist, in idx order.
func LoadFpFillerItems(corpusID string, idxs []int) ([]FpFillerItem, error) {
	rows := []FpFillerItem{}
	if len(idxs) == 0 {
		return rows, nil
	}
	err := DB.Where("corpus_id = ? AND idx IN ?", corpusID, idxs).Order("idx").Find(&rows).Error
	rows = slices.DeleteFunc(rows, func(r FpFillerItem) bool { return r.CorpusId != corpusID })
	return rows, err
}

// RenumberFpFillerItemTx moves item from of corpus corpusID to idx to; an
// item already moved (none at from) is left alone, so a resumed renumbering
// repeats nothing.
func RenumberFpFillerItemTx(tx *gorm.DB, corpusID string, from, to int) error {
	return tx.Model(&FpFillerItem{}).Where("corpus_id = ? AND idx = ?", corpusID, from).Update("idx", to).Error
}

// FpFillerDigestsExist reports which of digests an item of a draft or active
// corpus already has.
func FpFillerDigestsExist(digests []string) (map[string]bool, error) {
	found := map[string]bool{}
	live := DB.Model(&FpFillerCorpus{}).Select("corpus_id").Where("status IN ?", []string{FpFillerStatusDraft, FpFillerStatusActive})
	for chunk := range slices.Chunk(digests, fpFillerDigestChunk) {
		var rows []string
		if err := DB.Model(&FpFillerItem{}).Where("digest IN ? AND corpus_id IN (?)", chunk, live).
			Distinct().Pluck("digest", &rows).Error; err != nil {
			return nil, err
		}
		for _, d := range rows {
			found[d] = true
		}
	}
	return found, nil
}

// SetFpFillerCorpusStatusTx moves corpus corpusID from one of the statuses
// from to status with fields, and reports whether it did.
func SetFpFillerCorpusStatusTx(tx *gorm.DB, corpusID string, from []string, status string, fields map[string]any) (bool, error) {
	columns := map[string]any{"status": status}
	maps.Copy(columns, fields)
	result := tx.Model(&FpFillerCorpus{}).Where("corpus_id = ? AND status IN ?", corpusID, from).Updates(columns)
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected == 1, nil
}

// CountFpUnsentFillerRows counts the filler rows of corpus corpusID (probe
// id "<corpus_id>#<idx>") still planned or sent in a pending or running run:
// while there is one, the corpus's items must stay.
func CountFpUnsentFillerRows(corpusID string) (int64, error) {
	var n int64
	active := DB.Model(&FpRun{}).Select("id").Where("status IN ?", fpRunActiveStatuses)
	err := DB.Model(&FpRunRequest{}).
		Where("slot_role = ? AND probe_id LIKE ? AND status IN ? AND run_id IN (?)", FpSlotRoleFiller, corpusID+"#%",
			[]string{FpRunRequestStatusPlanned, FpRunRequestStatusSent}, active).
		Count(&n).Error
	return n, err
}

// DeleteFpFillerItems deletes up to limit items of corpus corpusID and
// returns how many it deleted.
func DeleteFpFillerItems(corpusID string, limit int) (int64, error) {
	var ids []int64
	if err := DB.Model(&FpFillerItem{}).Where("corpus_id = ?", corpusID).Order("id").Limit(limit).Pluck("id", &ids).Error; err != nil || len(ids) == 0 {
		return 0, err
	}
	result := DB.Where("id IN ?", ids).Delete(&FpFillerItem{})
	return result.RowsAffected, result.Error
}

// CountFpFillerItems counts the stored items of corpus corpusID.
func CountFpFillerItems(corpusID string) (int64, error) {
	var n int64
	err := DB.Model(&FpFillerItem{}).Where("corpus_id = ?", corpusID).Count(&n).Error
	return n, err
}
