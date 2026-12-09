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
	"fmt"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// FpLogState is the one row (Id 1) that orders appends to the transparency
// log. An appender locks it, appends entry TreeSize and moves it on; the
// compare-and-set in AdvanceFpLogState keeps two appenders from both taking
// the same index even where the row lock is a no-op (SQLite).
type FpLogState struct {
	Id       int64  `json:"id" gorm:"primaryKey;autoIncrement:false"`
	Origin   string `json:"origin" gorm:"type:varchar(255);not null;default:''"`
	TreeSize int64  `json:"tree_size" gorm:"type:bigint;not null;default:0"`
	// RootHash is hex.
	RootHash string `json:"root_hash" gorm:"type:varchar(64);not null;default:''"`
	// LastEntryTime makes entry times non-decreasing across masters with
	// skewed clocks.
	LastEntryTime int64 `json:"last_entry_time" gorm:"type:bigint;not null;default:0"`
	// LabelKeyEnc is the sealed HMAC key of anonymous channel labels (secret,
	// never rotated); LabelKeyCommitment is the hex SHA-256 commitment to it
	// that the genesis entry publishes.
	LabelKeyEnc        string `json:"-" gorm:"column:label_key_enc;type:text"`
	LabelKeyCommitment string `json:"-" gorm:"type:varchar(64);not null;default:''"`
	CreatedAt          int64  `json:"created_at" gorm:"type:bigint;not null;default:0"`
	UpdatedAt          int64  `json:"updated_at" gorm:"type:bigint;not null;default:0"`
}

func (FpLogState) TableName() string { return "fp_log_state" }

// FpLogStateID is the id of the single FpLogState row.
const FpLogStateID int64 = 1

// Anchor statuses: a Rekor request body is persisted but not yet accepted
// (prepared), an OTS receipt is held but not yet in a block (pending), the
// anchor is confirmed, or it failed permanently.
const (
	FpAnchorStatusPrepared  = "prepared"
	FpAnchorStatusPending   = "pending"
	FpAnchorStatusConfirmed = "confirmed"
	FpAnchorStatusFailed    = "failed"
)

// Anchor kinds: a Rekor entry or an OpenTimestamps calendar receipt.
const (
	FpAnchorKindRekor = "rekor"
	FpAnchorKindOTS   = "ots"
)

// fpLogQueryChunk bounds the ids of one IN list and the rows of one insert.
const fpLogQueryChunk = 500

// ErrFpLogConflict is returned by AdvanceFpLogState when another appender
// moved the tree first.
var ErrFpLogConflict = errors.New("fp_log_state: tree size changed concurrently")

// ---------------------------------------------------------------------------
// Log state
// ---------------------------------------------------------------------------

// GetFpLogState reads the log state with db (DB or a transaction), or
// returns (nil, nil) before the log is initialized.
func GetFpLogState(db *gorm.DB) (*FpLogState, error) {
	var states []FpLogState
	if err := db.Where("id = ?", FpLogStateID).Limit(1).Find(&states).Error; err != nil {
		return nil, err
	}
	if len(states) == 0 {
		return nil, nil
	}
	return &states[0], nil
}

// CreateFpLogState inserts s as the log state row and reports whether it was
// created; an existing row is left alone. s.Id is set to FpLogStateID.
func CreateFpLogState(tx *gorm.DB, s *FpLogState) (bool, error) {
	s.Id = FpLogStateID
	now := common.GetTimestamp()
	if s.CreatedAt == 0 {
		s.CreatedAt = now
	}
	if s.UpdatedAt == 0 {
		s.UpdatedAt = now
	}
	result := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(s)
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected == 1, nil
}

// LockFpLogState returns the log state locked until tx ends, or
// gorm.ErrRecordNotFound before the log is initialized. It is always the
// last lock of a transaction.
func LockFpLogState(tx *gorm.DB) (*FpLogState, error) {
	var state FpLogState
	if err := lockForUpdate(tx).First(&state, "id = ?", FpLogStateID).Error; err != nil {
		return nil, err
	}
	return &state, nil
}

// AdvanceFpLogState moves the tree from oldSize to newSize with its new root
// and last entry time. It returns ErrFpLogConflict when the tree is no
// longer at oldSize. tree_size always changes, so the changed-row count of
// MySQL equals the matched count.
func AdvanceFpLogState(tx *gorm.DB, oldSize, newSize int64, rootHex string, lastTime int64) error {
	if newSize <= oldSize {
		return fmt.Errorf("fp_log_state: tree size %d does not grow from %d", newSize, oldSize)
	}
	result := tx.Model(&FpLogState{}).
		Where("id = ? AND tree_size = ?", FpLogStateID, oldSize).
		Updates(map[string]any{
			"tree_size":       newSize,
			"root_hash":       rootHex,
			"last_entry_time": lastTime,
			"updated_at":      common.GetTimestamp(),
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrFpLogConflict
	}
	return nil
}

// ---------------------------------------------------------------------------
// Hashes and entries
// ---------------------------------------------------------------------------

// InsertFpLogHashes inserts tree hashes with tx in statements of at most 500
// rows.
func InsertFpLogHashes(tx *gorm.DB, rows []FpLogHash) error {
	if len(rows) == 0 {
		return nil
	}
	return tx.CreateInBatches(rows, fpLogQueryChunk).Error
}

// ReadFpLogHashes returns the stored hashes among indexes by storage index;
// missing indexes are absent from the map. locking reads with lockForUpdate,
// a current read on MySQL under repeatable read.
func ReadFpLogHashes(tx *gorm.DB, indexes []int64, locking bool) (map[int64]string, error) {
	hashes := make(map[int64]string, len(indexes))
	for start := 0; start < len(indexes); start += fpLogQueryChunk {
		chunk := indexes[start:min(start+fpLogQueryChunk, len(indexes))]
		query := tx
		if locking {
			query = lockForUpdate(tx)
		}
		var rows []FpLogHash
		if err := query.Where("storage_index IN ?", chunk).Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			hashes[row.StorageIndex] = row.Hash
		}
	}
	return hashes, nil
}

// InsertFpLogEntry inserts e with tx, setting CreatedAt when it is 0.
func InsertFpLogEntry(tx *gorm.DB, e *FpLogEntry) error {
	if e.CreatedAt == 0 {
		e.CreatedAt = common.GetTimestamp()
	}
	return tx.Create(e).Error
}

// HasFpLogEntryWithSubject reports whether an entry about subject exists. It
// is a locking read, called only under the log state lock, so it sees every
// committed entry on MySQL under repeatable read too.
func HasFpLogEntryWithSubject(tx *gorm.DB, subject string) (bool, error) {
	var ids []int64
	if err := lockForUpdate(tx).Model(&FpLogEntry{}).Where("subject = ?", subject).
		Limit(1).Pluck("id", &ids).Error; err != nil {
		return false, err
	}
	return len(ids) > 0, nil
}

// GetFpLogEntry returns gorm.ErrRecordNotFound when the log has no entry at
// index.
func GetFpLogEntry(index int64) (*FpLogEntry, error) {
	var entry FpLogEntry
	if err := DB.First(&entry, "log_index = ?", index).Error; err != nil {
		return nil, err
	}
	return &entry, nil
}

// FpLogEntryFilter selects log entries with log_index in [From, To) (To <= 0
// for no upper bound); empty strings match every value, others exactly.
type FpLogEntryFilter struct {
	From     int64
	To       int64
	Type     string
	Subject  string
	ModelKey string
}

// ListFpLogEntries returns the entries that match f in ascending log_index,
// at most limit of them (limit <= 0 for no limit). It stops before the
// canonical JSON of the entries passes maxBytes (maxBytes <= 0 for no
// limit), but always returns the first matching entry.
func ListFpLogEntries(f FpLogEntryFilter, limit int, maxBytes int) ([]FpLogEntry, error) {
	return ListFpLogEntriesTx(DB, f, limit, maxBytes)
}

// ListFpLogEntriesTx is ListFpLogEntries with tx (DB or a transaction).
func ListFpLogEntriesTx(tx *gorm.DB, f FpLogEntryFilter, limit int, maxBytes int) ([]FpLogEntry, error) {
	query := f.where(tx)
	if limit > 0 {
		query = query.Limit(limit)
	}
	var entries []FpLogEntry
	if err := query.Order("log_index").Find(&entries).Error; err != nil {
		return nil, err
	}
	entries = f.exact(entries)
	if maxBytes <= 0 {
		return entries, nil
	}
	total := 0
	for i, entry := range entries {
		total += len(entry.CanonicalJSON)
		if total > maxBytes && i > 0 {
			return entries[:i], nil
		}
	}
	return entries, nil
}

// GetLatestFpLogEntry returns the matching entry with the largest log_index
// whose created_at is at most maxCreatedAt (maxCreatedAt <= 0 for any
// time), or (nil, nil) when none matches.
func GetLatestFpLogEntry(tx *gorm.DB, f FpLogEntryFilter, maxCreatedAt int64) (*FpLogEntry, error) {
	query := f.where(tx)
	if maxCreatedAt > 0 {
		query = query.Where("created_at <= ?", maxCreatedAt)
	}
	var entries []FpLogEntry
	if err := query.Order("log_index DESC").Limit(1).Find(&entries).Error; err != nil {
		return nil, err
	}
	entries = f.exact(entries)
	if len(entries) == 0 {
		return nil, nil
	}
	return &entries[0], nil
}

func (f FpLogEntryFilter) where(tx *gorm.DB) *gorm.DB {
	query := tx.Where("log_index >= ?", f.From)
	if f.To > 0 {
		query = query.Where("log_index < ?", f.To)
	}
	if f.Type != "" {
		query = query.Where("type = ?", f.Type)
	}
	if f.Subject != "" {
		query = query.Where("subject = ?", f.Subject)
	}
	if f.ModelKey != "" {
		query = query.Where("model_key_hash = ?", fpKeyHash(f.ModelKey))
	}
	return query
}

// exact drops the entries whose subject equals f.Subject only under the
// collation: MySQL's default collations ignore case, accents and trailing
// spaces. The log writes lower-case ASCII subjects (run:<id>, ...), no two
// of which are equal under them, so only a subject asked in another form
// gets such entries, and then no entry matches exactly: a limit never cuts
// an exact match away.
func (f FpLogEntryFilter) exact(entries []FpLogEntry) []FpLogEntry {
	if f.Subject == "" {
		return entries
	}
	return slices.DeleteFunc(entries, func(e FpLogEntry) bool { return e.Subject != f.Subject })
}

// ---------------------------------------------------------------------------
// Checkpoints
// ---------------------------------------------------------------------------

// InsertFpCheckpoint inserts c and reports whether it was created; a
// checkpoint of the same tree size is left alone. CreatedAt is set when it
// is 0.
func InsertFpCheckpoint(tx *gorm.DB, c *FpCheckpoint) (bool, error) {
	if c.CreatedAt == 0 {
		c.CreatedAt = common.GetTimestamp()
	}
	result := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(c)
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected == 1, nil
}

// GetLatestFpCheckpoint returns the checkpoint of the largest tree, or
// (nil, nil) when there is none.
func GetLatestFpCheckpoint() (*FpCheckpoint, error) {
	var checkpoints []FpCheckpoint
	if err := DB.Order("tree_size DESC").Limit(1).Find(&checkpoints).Error; err != nil {
		return nil, err
	}
	if len(checkpoints) == 0 {
		return nil, nil
	}
	return &checkpoints[0], nil
}

// GetFpCheckpoint returns gorm.ErrRecordNotFound when no checkpoint has
// tree size size.
func GetFpCheckpoint(size int64) (*FpCheckpoint, error) {
	var checkpoint FpCheckpoint
	if err := DB.First(&checkpoint, "tree_size = ?", size).Error; err != nil {
		return nil, err
	}
	return &checkpoint, nil
}

// ListFpCheckpoints returns the checkpoints of trees larger than afterSize,
// smallest first, at most limit (limit <= 0 for every row).
func ListFpCheckpoints(afterSize int64, limit int) ([]FpCheckpoint, error) {
	return ListFpCheckpointsTx(DB, afterSize, limit)
}

// ListFpCheckpointsTx is ListFpCheckpoints with tx (DB or a transaction).
func ListFpCheckpointsTx(tx *gorm.DB, afterSize int64, limit int) ([]FpCheckpoint, error) {
	query := tx.Where("tree_size > ?", afterSize).Order("tree_size")
	if limit > 0 {
		query = query.Limit(limit)
	}
	checkpoints := []FpCheckpoint{}
	err := query.Find(&checkpoints).Error
	return checkpoints, err
}

// ---------------------------------------------------------------------------
// Anchors
// ---------------------------------------------------------------------------

// CreateFpAnchor inserts a and reports whether it was created; a row of the
// same checkpoint, kind and target is left alone. CreatedAt and UpdatedAt
// are set when they are 0.
func CreateFpAnchor(a *FpAnchor) (bool, error) {
	if a.Kind == "" || a.Target == "" {
		return false, errors.New("fp_anchors: kind and target are required")
	}
	now := common.GetTimestamp()
	if a.CreatedAt == 0 {
		a.CreatedAt = now
	}
	if a.UpdatedAt == 0 {
		a.UpdatedAt = now
	}
	a.LastError = truncateFpColumn(a.LastError, 255)
	result := DB.Clauses(clause.OnConflict{DoNothing: true}).Create(a)
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected == 1, nil
}

// UpdateFpAnchor writes fields and updated_at to an anchor still in
// fromStatus. It reports false, without an error, when the anchor is missing
// or has moved on. last_error is cut to its column.
func UpdateFpAnchor(id int64, fromStatus string, fields map[string]any) (bool, error) {
	updates, err := fpUpdateColumns(&FpAnchor{}, fields)
	if err != nil {
		return false, err
	}
	if text, ok := updates["last_error"].(string); ok {
		updates["last_error"] = truncateFpColumn(text, 255)
	}
	updates["updated_at"] = common.GetTimestamp()
	result := DB.Model(&FpAnchor{}).Where("id = ? AND status = ?", id, fromStatus).Updates(updates)
	if result.Error != nil {
		return false, result.Error
	}
	if result.RowsAffected == 1 {
		return true, nil
	}
	// MySQL counts only changed rows: an update in the same second that
	// writes the stored values matches without changing anything. An update
	// that moves the anchor out of fromStatus always changes the row, so
	// when it matched none it lost the race.
	if status, ok := updates["status"].(string); ok && status != fromStatus {
		return false, nil
	}
	var count int64
	if err := DB.Model(&FpAnchor{}).Where("id = ? AND status = ?", id, fromStatus).Count(&count).Error; err != nil {
		return false, err
	}
	return count == 1, nil
}

// ListDueFpAnchors returns the anchors in status whose next attempt is due
// at now, earliest first, at most limit (limit <= 0 for every row).
func ListDueFpAnchors(status string, now int64, limit int) ([]FpAnchor, error) {
	query := DB.Where("status = ? AND next_attempt_at <= ?", status, now).Order("next_attempt_at, id")
	if limit > 0 {
		query = query.Limit(limit)
	}
	anchors := []FpAnchor{}
	err := query.Find(&anchors).Error
	return anchors, err
}

// ListFpAnchors returns the anchors of the checkpoint of tree size
// checkpointSize when it is positive, otherwise of the checkpoints from
// fromSize on, ordered by checkpoint and id, at most limit (limit <= 0 for
// every row). RequestBody is not loaded.
func ListFpAnchors(fromSize, checkpointSize int64, limit int) ([]FpAnchor, error) {
	query := DB.Model(&FpAnchor{})
	if checkpointSize > 0 {
		query = query.Where("checkpoint_size = ?", checkpointSize)
	} else {
		query = query.Where("checkpoint_size >= ?", fromSize)
	}
	if limit > 0 {
		query = query.Limit(limit)
	}
	anchors := []FpAnchor{}
	err := query.Omit("request_body").Order("checkpoint_size, id").Find(&anchors).Error
	return anchors, err
}

// GetFpAnchor returns gorm.ErrRecordNotFound when id does not exist.
func GetFpAnchor(id int64) (*FpAnchor, error) {
	var anchor FpAnchor
	if err := DB.First(&anchor, "id = ?", id).Error; err != nil {
		return nil, err
	}
	return &anchor, nil
}

// GetLatestConfirmedFpAnchor returns the confirmed anchor of kind with the
// largest checkpoint, or (nil, nil) when there is none. RequestBody is not
// loaded.
func GetLatestConfirmedFpAnchor(kind string) (*FpAnchor, error) {
	var anchors []FpAnchor
	if err := DB.Omit("request_body").Where("kind = ? AND status = ?", kind, FpAnchorStatusConfirmed).
		Order("checkpoint_size DESC, id DESC").Limit(1).Find(&anchors).Error; err != nil {
		return nil, err
	}
	if len(anchors) == 0 {
		return nil, nil
	}
	return &anchors[0], nil
}

// ListRecentFpAnchorSets returns the anchors of the sets newest checkpoints
// that have anchors, ordered by checkpoint and id. RequestBody is not
// loaded.
func ListRecentFpAnchorSets(sets int) ([]FpAnchor, error) {
	var sizes []int64
	if err := DB.Model(&FpAnchor{}).Distinct("checkpoint_size").Order("checkpoint_size DESC").
		Limit(sets).Pluck("checkpoint_size", &sizes).Error; err != nil {
		return nil, err
	}
	anchors := []FpAnchor{}
	if len(sizes) == 0 {
		return anchors, nil
	}
	err := DB.Omit("request_body").Where("checkpoint_size >= ?", slices.Min(sizes)).
		Order("checkpoint_size, id").Find(&anchors).Error
	return anchors, err
}

// ListConfirmedFpAnchorCheckpoints returns, in ascending order, the tree
// sizes of the checkpoints that have an anchor of kind confirmed at or after
// since.
func ListConfirmedFpAnchorCheckpoints(kind string, since int64) ([]int64, error) {
	sizes := []int64{}
	err := DB.Model(&FpAnchor{}).Where("kind = ? AND status = ? AND confirmed_at >= ?", kind, FpAnchorStatusConfirmed, since).
		Distinct("checkpoint_size").Order("checkpoint_size").Pluck("checkpoint_size", &sizes).Error
	return sizes, err
}

// FpAnchorGroup is the anchors of one kind in one status: how many there
// are and the newest of them, loaded without RequestBody and Receipt.
type FpAnchorGroup struct {
	Kind   string
	Status string
	Count  int64
	Latest FpAnchor
}

// SummarizeFpAnchors returns the anchors grouped by kind and status,
// ordered by kind and status.
func SummarizeFpAnchors() ([]FpAnchorGroup, error) {
	var counts []struct {
		Kind        string
		Status      string
		AnchorCount int64
		LatestId    int64
	}
	if err := DB.Model(&FpAnchor{}).Select("kind, status, COUNT(*) AS anchor_count, MAX(id) AS latest_id").
		Group("kind, status").Order("kind, status").Scan(&counts).Error; err != nil {
		return nil, err
	}
	ids := make([]int64, len(counts))
	for i, c := range counts {
		ids[i] = c.LatestId
	}
	latest := map[int64]FpAnchor{}
	for chunk := range slices.Chunk(ids, fpLogQueryChunk) {
		var rows []FpAnchor
		if err := DB.Omit("request_body", "receipt").Where("id IN ?", chunk).Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			latest[row.Id] = row
		}
	}
	groups := make([]FpAnchorGroup, len(counts))
	for i, c := range counts {
		groups[i] = FpAnchorGroup{Kind: c.Kind, Status: c.Status, Count: c.AnchorCount, Latest: latest[c.LatestId]}
	}
	return groups, nil
}

// ListFpAdminNoticesByKind returns the dedupe rows of the root notices of
// kinds, the most recently sent first, at most limit.
func ListFpAdminNoticesByKind(kinds []string, limit int) ([]FpAdminNotice, error) {
	notices := []FpAdminNotice{}
	if len(kinds) == 0 {
		return notices, nil
	}
	err := DB.Where("kind IN ?", kinds).Order("last_sent_at DESC, id DESC").Limit(limit).Find(&notices).Error
	return notices, err
}

// ---------------------------------------------------------------------------
// Probe batch lifecycle
// ---------------------------------------------------------------------------

// IncrementFpProbeBatchUses counts one more use of an active batch, unless
// the batch has reached its committed max_uses (fallbackMaxUses, at least 1,
// when the batch was committed without one). It reports false, without an
// error, when the batch can no longer be used.
func IncrementFpProbeBatchUses(tx *gorm.DB, batchID string, fallbackMaxUses int) (bool, error) {
	if fallbackMaxUses < 1 {
		return false, errors.New("fp_probe_batches: the fallback max uses must be at least 1")
	}
	result := tx.Model(&FpProbeBatch{}).
		Where("batch_id = ? AND status = ? AND uses < CASE WHEN max_uses > 0 THEN max_uses ELSE ? END",
			batchID, FpBatchStatusActive, fallbackMaxUses).
		Update("uses", gorm.Expr("uses + 1"))
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected == 1, nil
}

// LockFpProbeBatch returns the batch with its content, locked until tx ends,
// or gorm.ErrRecordNotFound.
func LockFpProbeBatch(tx *gorm.DB, batchID string) (*FpProbeBatch, error) {
	var batch FpProbeBatch
	if err := lockForUpdate(tx).First(&batch, "batch_id = ?", batchID).Error; err != nil {
		return nil, err
	}
	return &batch, nil
}

// ListFpProbeBatchIDsTx returns the batch ids of the batches that match
// filter, oldest first, read with tx.
func ListFpProbeBatchIDsTx(tx *gorm.DB, filter FpProbeBatchFilter) ([]string, error) {
	var batches []FpProbeBatch
	if err := filter.where(tx.Model(&FpProbeBatch{})).Select("batch_id", "model_key").Order("id").Find(&batches).Error; err != nil {
		return nil, err
	}
	ids := []string{}
	for _, batch := range filter.exact(batches) {
		ids = append(ids, batch.BatchId)
	}
	return ids, nil
}

// ListFpProbeBatchesByStatus returns the batches in status, oldest first, at
// most limit (limit <= 0 for every row). Content is not loaded.
func ListFpProbeBatchesByStatus(status string, limit int) ([]FpProbeBatch, error) {
	query := DB.Where("status = ?", status).Order("id")
	if limit > 0 {
		query = query.Limit(limit)
	}
	batches := []FpProbeBatch{}
	err := query.Omit("content").Find(&batches).Error
	return batches, err
}

// CountActiveFpProbeBatches counts the active batches of exactly modelKey
// and layer, restricted to batchIDs when it is not nil (an empty, non-nil
// list counts nothing). The keys are compared here, since the SQL match is
// collated.
func CountActiveFpProbeBatches(modelKey, layer string, batchIDs []string) (int64, error) {
	base := func() *gorm.DB {
		return DB.Model(&FpProbeBatch{}).
			Where("model_key = ? AND layer = ? AND status = ?", modelKey, layer, FpBatchStatusActive)
	}
	var keys []string
	if batchIDs == nil {
		if err := base().Pluck("model_key", &keys).Error; err != nil {
			return 0, err
		}
	}
	for start := 0; start < len(batchIDs); start += fpLogQueryChunk {
		chunk := batchIDs[start:min(start+fpLogQueryChunk, len(batchIDs))]
		var chunkKeys []string
		if err := base().Where("batch_id IN ?", chunk).Pluck("model_key", &chunkKeys).Error; err != nil {
			return 0, err
		}
		keys = append(keys, chunkKeys...)
	}
	var count int64
	for _, key := range keys {
		if key == modelKey {
			count++
		}
	}
	return count, nil
}

// CountUnloggedFpRunsUsingBatch counts the audit and drift runs that list the
// batch and may still produce a log entry: non-lab runs that are pending or
// running, or that sent a probe and are not logged yet. A batch is revealed
// only when this is 0.
func CountUnloggedFpRunsUsingBatch(batchID string) (int64, error) {
	return CountUnloggedFpRunsUsingBatchTx(DB, batchID)
}

// CountUnloggedFpRunsUsingBatchTx is CountUnloggedFpRunsUsingBatch with tx
// (DB or a transaction): the reveal counts in its own transaction, after it
// has locked the batch row.
func CountUnloggedFpRunsUsingBatchTx(tx *gorm.DB, batchID string) (int64, error) {
	var count int64
	err := tx.Model(&FpRun{}).
		Where("kind IN ? AND network_policy <> ?", fpLoggedRunKinds, FpNetworkPolicyLab).
		Where("status IN ? OR (probes_sent > 0 AND log_index = ?)", fpRunActiveStatuses, FpLogIndexNone).
		Where("batch_ids LIKE ? ESCAPE '!'", "%"+escapeFpLike(`"`+batchID+`"`)+"%").
		Count(&count).Error
	return count, err
}

// escapeFpLike escapes the LIKE wildcards of value with '!', the escape
// character every supported database accepts in an ESCAPE clause.
func escapeFpLike(value string) string {
	return strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(value)
}

// DiscardFpDraftBatch moves a draft batch to discarded. It reports false,
// without an error, when the batch is missing or no longer a draft.
func DiscardFpDraftBatch(tx *gorm.DB, batchID string) (bool, error) {
	result := tx.Model(&FpProbeBatch{}).
		Where("batch_id = ? AND status = ?", batchID, FpBatchStatusDraft).
		Update("status", FpBatchStatusDiscarded)
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected == 1, nil
}

// IsFpLogRetryable reports whether an append failed only because another
// transaction got in the way, so the whole transaction may be retried: a
// tree size conflict, a MySQL deadlock or lock wait timeout, a PostgreSQL
// serialization failure, deadlock or lock refusal, or a busy SQLite
// database.
func IsFpLogRetryable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrFpLogConflict) {
		return true
	}
	var mysqlErr *mysql.MySQLError
	if errors.As(err, &mysqlErr) {
		return mysqlErr.Number == 1213 || mysqlErr.Number == 1205
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "40001", "40P01", "55P03":
			return true
		}
		return false
	}
	text := err.Error()
	return strings.Contains(text, "database is locked") || strings.Contains(text, "SQLITE_BUSY")
}

// ---------------------------------------------------------------------------
// Rows the transparency log records
// ---------------------------------------------------------------------------

// LockFpMethodVersion returns the method version named version, locked until
// tx ends, or (nil, nil) when there is none.
func LockFpMethodVersion(tx *gorm.DB, version string) (*FpMethodVersion, error) {
	var versions []FpMethodVersion
	if err := lockForUpdate(tx).Where("version = ?", version).Limit(1).Find(&versions).Error; err != nil {
		return nil, err
	}
	if len(versions) == 0 {
		return nil, nil
	}
	return &versions[0], nil
}

// ListFpMethodVersionsTx returns every method version, oldest first (the
// order of activation), locked until tx ends when locking is set.
func ListFpMethodVersionsTx(tx *gorm.DB, locking bool) ([]FpMethodVersion, error) {
	query := tx
	if locking {
		query = lockForUpdate(tx)
	}
	versions := []FpMethodVersion{}
	err := query.Order("id").Find(&versions).Error
	return versions, err
}

// ListActiveFpBaselinesTx returns the active baselines, oldest first, locked
// until tx ends when locking is set.
func ListActiveFpBaselinesTx(tx *gorm.DB, locking bool) ([]FpBaseline, error) {
	query := tx
	if locking {
		query = lockForUpdate(tx)
	}
	baselines := []FpBaseline{}
	err := query.Where("status = ?", FpBaselineStatusActive).Order("id").Find(&baselines).Error
	return baselines, err
}

// GetActiveFpMethodVersionTx is GetActiveFpMethodVersion read with tx (DB or
// a transaction).
func GetActiveFpMethodVersionTx(tx *gorm.DB) (*FpMethodVersion, error) {
	var versions []FpMethodVersion
	if err := tx.Where("status = ?", FpMethodStatusActive).Order("id DESC").Limit(1).Find(&versions).Error; err != nil {
		return nil, err
	}
	if len(versions) == 0 {
		return nil, nil
	}
	return &versions[0], nil
}

// GetFpBaselineTx is GetFpBaseline read with tx (DB or a transaction),
// without a lock.
func GetFpBaselineTx(tx *gorm.DB, id int64) (*FpBaseline, error) {
	var baseline FpBaseline
	if err := tx.First(&baseline, "id = ?", id).Error; err != nil {
		return nil, err
	}
	return &baseline, nil
}

// ListFpBaselineStaleAtTx returns, of the baselines ids, those marked
// stale with when they were (stale_at), read with tx without a lock; only
// the two columns are read.
func ListFpBaselineStaleAtTx(tx *gorm.DB, ids []int64) (map[int64]int64, error) {
	staleAt := map[int64]int64{}
	if len(ids) == 0 {
		return staleAt, nil
	}
	var rows []FpBaseline
	if err := tx.Model(&FpBaseline{}).Select("id", "stale_at").Where("id IN ? AND stale_at > ?", ids, 0).Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, r := range rows {
		staleAt[r.Id] = r.StaleAt
	}
	return staleAt, nil
}

// ListFpBaselinesByStatusTx returns the baselines of exactly modelKey in one
// of statuses, newest first, read with tx (DB or a transaction) without a
// lock.
func ListFpBaselinesByStatusTx(tx *gorm.DB, modelKey string, statuses []string) ([]FpBaseline, error) {
	baselines := []FpBaseline{}
	if err := tx.Where("model_key = ? AND status IN ?", modelKey, statuses).Order("id DESC").Find(&baselines).Error; err != nil {
		return nil, err
	}
	return slices.DeleteFunc(baselines, func(b FpBaseline) bool { return b.ModelKey != modelKey }), nil
}

// ListFpBaselinesInStatuses returns the baselines of every model in one of
// statuses, newest first.
func ListFpBaselinesInStatuses(statuses []string) ([]FpBaseline, error) {
	baselines := []FpBaseline{}
	err := DB.Where("status IN ?", statuses).Order("id DESC").Find(&baselines).Error
	return baselines, err
}

// LockFpBaseline returns the baseline locked until tx ends, or
// gorm.ErrRecordNotFound.
func LockFpBaseline(tx *gorm.DB, id int64) (*FpBaseline, error) {
	var baseline FpBaseline
	if err := lockForUpdate(tx).First(&baseline, "id = ?", id).Error; err != nil {
		return nil, err
	}
	return &baseline, nil
}

// GetLatestLoggedFpBaseline returns the logged baseline of exactly modelKey
// and sourceType with the largest log index, other than exceptID, or (nil,
// nil): the baseline a newly activated one supersedes in the log. Only Id,
// LogIndex and ModelKey are read.
func GetLatestLoggedFpBaseline(tx *gorm.DB, modelKey, sourceType string, exceptID int64) (*FpBaseline, error) {
	var baselines []FpBaseline
	if err := tx.Select("id", "log_index", "model_key").
		Where("model_key = ? AND source_type = ? AND id <> ? AND log_index >= 0", modelKey, sourceType, exceptID).
		Order("log_index DESC").Find(&baselines).Error; err != nil {
		return nil, err
	}
	for i := range baselines {
		if baselines[i].ModelKey == modelKey {
			return &baselines[i], nil
		}
	}
	return nil, nil
}

// LockFpEvalResults returns the evaluation results of the baseline, oldest
// first, locked until tx ends.
func LockFpEvalResults(tx *gorm.DB, baselineID int64) ([]FpEvalResult, error) {
	results := []FpEvalResult{}
	err := lockForUpdate(tx).Where("baseline_id = ?", baselineID).Order("id").Find(&results).Error
	return results, err
}

// GetFpProbeBatchesTx returns the batches among batchIDs by batch id,
// without their content; missing ids are absent from the map.
func GetFpProbeBatchesTx(tx *gorm.DB, batchIDs []string) (map[string]FpProbeBatch, error) {
	batches := make(map[string]FpProbeBatch, len(batchIDs))
	for start := 0; start < len(batchIDs); start += fpLogQueryChunk {
		chunk := batchIDs[start:min(start+fpLogQueryChunk, len(batchIDs))]
		var rows []FpProbeBatch
		if err := tx.Omit("content").Where("batch_id IN ?", chunk).Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			batches[row.BatchId] = row
		}
	}
	return batches, nil
}

// GetFpRunLogIndex returns the log index of run id, or
// gorm.ErrRecordNotFound.
func GetFpRunLogIndex(tx *gorm.DB, id int64) (int64, error) {
	var run FpRun
	if err := tx.Select("id", "log_index").First(&run, "id = ?", id).Error; err != nil {
		return 0, err
	}
	return run.LogIndex, nil
}

// SetFpLogIndex writes the log index of the row id of the table of row
// (&FpMethodVersion{}, &FpBaseline{}, &FpEvalResult{}, &FpRun{}, ...).
func SetFpLogIndex(tx *gorm.DB, row any, id, index int64) error {
	return tx.Model(row).Where("id = ?", id).Update("log_index", index).Error
}

// ListFpChannelNames returns the id, name and base URL of every channel:
// what public admin text must not reveal.
func ListFpChannelNames() ([]Channel, error) {
	channels := []Channel{}
	err := DB.Select("id", "name", "base_url").Find(&channels).Error
	return channels, err
}
