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
	"cmp"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"

	"gorm.io/gorm"
)

// Tables of the simpler model audit setup: root's vendor keys, the key-less
// quick checks and the queue of confirmed baseline registrations. They
// follow the table rules at the top of fingerprint.go. This file also holds
// the batched reads of the console (one statement per chunk of keys, never
// one per site name), which matter on a remote database.

// fpEasyChunk bounds the bind parameters of one IN list.
const fpEasyChunk = 500

// Vendor key sources (FpVendorKey.Source).
const (
	FpVendorSourceOpenRouter = "openrouter"
	FpVendorSourceOpenAI     = "openai"
	FpVendorSourceAnthropic  = "anthropic"
	FpVendorSourceGoogle     = "google"
)

// FpNameVendor is the built-in vendor a model name names by the ordered
// vendor rules of the model square (inferDefaultVendor: the name lower-cased,
// without a leading [line] tag), or "" when no rule names one. The quick
// checks use it to tell a model id of a vendor they cannot read (grok-4)
// from a name that says no model at all (best-coder).
func FpNameVendor(name string) string { return inferDefaultVendor(name) }

// FpVendorSources are the vendor key sources in the order the console lists
// them.
var FpVendorSources = []string{FpVendorSourceOpenRouter, FpVendorSourceOpenAI, FpVendorSourceAnthropic, FpVendorSourceGoogle}

// FpVendorKey is root's API key for one reference source, sealed with the
// fingerprint data key. The key never leaves the server; KeyHint is "…" and
// its last four characters.
type FpVendorKey struct {
	Id              int64  `json:"id" gorm:"primaryKey;autoIncrement"`
	Source          string `json:"source" gorm:"type:varchar(16);not null;uniqueIndex:idx_fp_vendor_keys_source"`
	KeyEnc          string `json:"-" gorm:"column:key_enc;type:text"`
	KeyHint         string `json:"key_hint" gorm:"type:varchar(16);not null;default:''"`
	CreatedAt       int64  `json:"created_at" gorm:"type:bigint;not null;default:0"`
	UpdatedAt       int64  `json:"updated_at" gorm:"type:bigint;not null;default:0"`
	UpdatedBy       int    `json:"updated_by" gorm:"not null;default:0"`
	LastCheckAt     int64  `json:"last_check_at" gorm:"type:bigint;not null;default:0"`
	LastCheckStatus string `json:"last_check_status" gorm:"type:varchar(32);not null;default:''"`
}

func (FpVendorKey) TableName() string { return "fp_vendor_keys" }

// GetFpVendorKey returns the key of source, or (nil, nil).
func GetFpVendorKey(source string) (*FpVendorKey, error) {
	var keys []FpVendorKey
	if err := DB.Where("source = ?", source).Limit(1).Find(&keys).Error; err != nil {
		return nil, err
	}
	if len(keys) == 0 || keys[0].Source != source {
		return nil, nil
	}
	return &keys[0], nil
}

// ListFpVendorKeys returns every stored vendor key row.
func ListFpVendorKeys() ([]FpVendorKey, error) {
	keys := []FpVendorKey{}
	err := DB.Order("id").Find(&keys).Error
	return keys, err
}

// SaveFpVendorKey inserts the key of k.Source, or rewrites the stored one
// (sealed key, hint, updated_at/by; the check columns are reset). A
// concurrent insert of the same source is resolved by updating the row
// that won.
func SaveFpVendorKey(k *FpVendorKey) error {
	now := common.GetTimestamp()
	k.UpdatedAt, k.LastCheckAt, k.LastCheckStatus = now, 0, ""
	update := func() error {
		existing, err := GetFpVendorKey(k.Source)
		if err != nil {
			return err
		}
		if existing == nil {
			return gorm.ErrRecordNotFound
		}
		k.Id, k.CreatedAt = existing.Id, existing.CreatedAt
		return DB.Model(&FpVendorKey{}).Where("id = ?", existing.Id).Updates(map[string]any{
			"key_enc": k.KeyEnc, "key_hint": k.KeyHint, "updated_at": now, "updated_by": k.UpdatedBy,
			"last_check_at": int64(0), "last_check_status": "",
		}).Error
	}
	existing, err := GetFpVendorKey(k.Source)
	if err != nil {
		return err
	}
	if existing != nil {
		return update()
	}
	k.Id, k.CreatedAt = 0, now
	if err := DB.Create(k).Error; err != nil {
		// Another node inserted the source meanwhile.
		return update()
	}
	return nil
}

// DeleteFpVendorKey deletes the key of source (no error when absent).
func DeleteFpVendorKey(source string) error {
	return DB.Where("source = ?", source).Delete(&FpVendorKey{}).Error
}

// UpdateFpVendorKeyCheck records the last check of the key of source.
func UpdateFpVendorKeyCheck(source, status string, at int64) error {
	return DB.Model(&FpVendorKey{}).Where("source = ?", source).
		Updates(map[string]any{"last_check_status": status, "last_check_at": at}).Error
}

// FpReferenceKeySlot is the source type and vendor of a direct reference
// that has no key of its own (ListFpReferencesWithoutOwnKey).
type FpReferenceKeySlot struct {
	SourceType string
	Vendor     string
}

// ListFpReferencesWithoutOwnKey returns the source type and vendor of every
// direct reference (channel_id 0) without a key of its own: the references
// that use a vendor key. One statement.
func ListFpReferencesWithoutOwnKey() ([]FpReferenceKeySlot, error) {
	var rows []FpReferenceKeySlot
	err := DB.Model(&FpReference{}).Select("source_type", "vendor").
		Where("channel_id = ? AND (api_key_enc IS NULL OR api_key_enc = ?)", 0, "").
		Scan(&rows).Error
	return rows, err
}

// ---------------------------------------------------------------------------
// Quick checks
// ---------------------------------------------------------------------------

// Quick check statuses, paths, sets and triggers.
const (
	FpQuickCheckStatusPending   = "pending"
	FpQuickCheckStatusRunning   = "running"
	FpQuickCheckStatusSucceeded = "succeeded"
	FpQuickCheckStatusFailed    = "failed"
	FpQuickCheckStatusCancelled = "cancelled"

	FpQuickCheckPathSite    = "site"
	FpQuickCheckPathChannel = "channel"

	FpQuickCheckTriggerManual = "manual"
	FpQuickCheckTriggerDaily  = "daily"
	// FpQuickCheckTriggerConfirm is a planner re-check: of a name whose
	// latest quick finding waits for its second, independent check, or of a
	// confirmed mismatch that may clear.
	FpQuickCheckTriggerConfirm = "confirm"
)

// Readings of a finished site-path or channel-path check (FpQuickCheck.Reading),
// written only for a succeeded check; empty otherwise and for rows written
// before the column.
const (
	FpQuickReadingConsistent     = "consistent"
	FpQuickReadingFinding        = "finding"
	FpQuickReadingInconclusive   = "inconclusive"
	FpQuickReadingMappingDiffers = "mapping_differs"
	FpQuickReadingNoReading      = "no_reading"
	FpQuickReadingUnsupported    = "unsupported"
)

var (
	fpQuickCheckActiveStatuses   = []string{FpQuickCheckStatusPending, FpQuickCheckStatusRunning}
	fpQuickCheckFinishedStatuses = []string{FpQuickCheckStatusSucceeded, FpQuickCheckStatusFailed, FpQuickCheckStatusCancelled}
)

// FpQuickCheck is one key-less quick check of a site name (on the site path,
// or one channel on the channel path). It is a heuristic reading, never in
// the transparency log: the succeeded site-path rows feed the user page as
// the quick basis of a name's public state (derived on read from Reading,
// AccuseKey and Strength), never fp_model_status. Signals holds codes,
// counts and model ids only, never upstream text.
type FpQuickCheck struct {
	Id             int64  `json:"id" gorm:"primaryKey;autoIncrement"`
	TargetId       int64  `json:"target_id" gorm:"type:bigint;not null;default:0;index:idx_fp_quick_checks_target,priority:1"`
	PublicName     string `json:"public_name" gorm:"type:varchar(128);not null;default:''"`
	Path           string `json:"path" gorm:"type:varchar(16);not null;default:''"`
	ChannelId      int    `json:"channel_id" gorm:"not null;default:0"`
	AuditGroup     string `json:"audit_group" gorm:"type:varchar(64);not null;default:''"`
	CheckSet       string `json:"check_set" gorm:"type:varchar(16);not null;default:''"`
	TriggerKind    string `json:"trigger_kind" gorm:"type:varchar(16);not null;default:''"`
	Status         string `json:"status" gorm:"type:varchar(16);not null;default:'';index:idx_fp_quick_checks_status,priority:1"`
	ScheduledAt    int64  `json:"scheduled_at" gorm:"type:bigint;not null;default:0;index:idx_fp_quick_checks_status,priority:2"`
	ClaimedFamily  string `json:"claimed_family" gorm:"type:varchar(16);not null;default:''"`
	ClaimedModel   string `json:"claimed_model" gorm:"type:varchar(128);not null;default:''"`
	Verdict        string `json:"verdict" gorm:"type:varchar(24);not null;default:''"`
	DetectedFamily string `json:"detected_family" gorm:"type:varchar(32);not null;default:''"`
	DetectedModel  string `json:"detected_model" gorm:"type:varchar(128);not null;default:''"`
	Strength       string `json:"strength" gorm:"type:varchar(16);not null;default:''"`
	// Reading is what the check says publicly (FpQuickReading*), AccuseKey
	// the model or family a finding names (the key a second finding must
	// repeat); both '' unless the check succeeded.
	Reading         string  `json:"reading" gorm:"type:varchar(16);not null;default:''"`
	AccuseKey       string  `json:"accuse_key" gorm:"type:varchar(128);not null;default:''"`
	Signals         string  `json:"signals" gorm:"type:text"`
	RequestsPlanned int     `json:"requests_planned" gorm:"not null;default:0"`
	RequestsSent    int     `json:"requests_sent" gorm:"not null;default:0"`
	TokensUsed      int64   `json:"tokens_used" gorm:"type:bigint;not null;default:0"`
	CostUsd         float64 `json:"cost_usd" gorm:"column:cost_usd;not null;default:0"`
	EstimateUsd     float64 `json:"estimate_usd" gorm:"column:estimate_usd;not null;default:0"`
	PriceBasis      string  `json:"price_basis" gorm:"type:varchar(16);not null;default:''"`
	BudgetDay       int64   `json:"budget_day" gorm:"type:bigint;not null;default:0"`
	ReservedUsd     float64 `json:"reserved_usd" gorm:"column:reserved_usd;not null;default:0"`
	ReservedTokens  int64   `json:"reserved_tokens" gorm:"type:bigint;not null;default:0"`
	SettledAt       int64   `json:"settled_at" gorm:"type:bigint;not null;default:0"`
	// Error is the JSON {"key","params"} of a common.Message, "" when none.
	Error         string `json:"error" gorm:"type:text"`
	EngineVersion string `json:"engine_version" gorm:"type:varchar(64);not null;default:''"`
	CreatedBy     int    `json:"created_by" gorm:"not null;default:0"`
	CreatedAt     int64  `json:"created_at" gorm:"type:bigint;not null;default:0;index:idx_fp_quick_checks_target,priority:2;index:idx_fp_quick_checks_created"`
	StartedAt     int64  `json:"started_at" gorm:"type:bigint;not null;default:0"`
	FinishedAt    int64  `json:"finished_at" gorm:"type:bigint;not null;default:0"`
	HeartbeatAt   int64  `json:"heartbeat_at" gorm:"type:bigint;not null;default:0"`
}

func (FpQuickCheck) TableName() string { return "fp_quick_checks" }

func (q *FpQuickCheck) BeforeSave(*gorm.DB) error {
	q.Signals = cleanFpText(q.Signals)
	q.Error = cleanFpText(q.Error)
	return requireFiniteFpColumns("fp_quick_checks",
		fpFloatColumn{"cost_usd", q.CostUsd},
		fpFloatColumn{"estimate_usd", q.EstimateUsd},
		fpFloatColumn{"reserved_usd", q.ReservedUsd})
}

// fpQuickCheckBriefColumns are the columns of the brief reads: never
// signals.
var fpQuickCheckBriefColumns = []string{"id", "target_id", "public_name", "path", "channel_id", "audit_group", "check_set",
	"trigger_kind", "status", "scheduled_at", "claimed_family", "claimed_model", "verdict", "detected_family", "detected_model",
	"strength", "reading", "accuse_key", "requests_planned", "requests_sent", "tokens_used", "cost_usd", "estimate_usd",
	"price_basis", "error", "engine_version", "created_at", "started_at", "finished_at"}

// CreateFpQuickChecks inserts rows in statements of at most 500 rows,
// setting CreatedAt where it is 0. Ids are written back.
func CreateFpQuickChecks(rows []FpQuickCheck) error {
	return CreateFpQuickChecksTx(DB, rows)
}

// CreateFpQuickChecksTx is CreateFpQuickChecks with tx.
func CreateFpQuickChecksTx(tx *gorm.DB, rows []FpQuickCheck) error {
	if len(rows) == 0 {
		return nil
	}
	now := common.GetTimestamp()
	for i := range rows {
		if rows[i].CreatedAt == 0 {
			rows[i].CreatedAt = now
		}
	}
	return tx.CreateInBatches(rows, fpEasyChunk).Error
}

// ClaimDueFpQuickCheck claims the oldest pending check scheduled at or
// before now (scheduled_at, then id), leaving out the site-path checks of
// busySiteGroups (audit groups whose site-path check is running on this
// node: one at a time per group, so a claimed row never waits for its group
// and its start time measures the real run): a conditional update moves it
// to running, so two nodes never claim one row. (nil, nil) when none is
// due.
func ClaimDueFpQuickCheck(now int64, busySiteGroups []string) (*FpQuickCheck, error) {
	for range 5 {
		var rows []FpQuickCheck
		query := DB.Where("status = ? AND scheduled_at <= ?", FpQuickCheckStatusPending, now)
		if len(busySiteGroups) > 0 {
			query = query.Where("NOT (path = ? AND audit_group IN ?)", FpQuickCheckPathSite, busySiteGroups)
		}
		if err := query.Order("scheduled_at").Order("id").Limit(1).Find(&rows).Error; err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			return nil, nil
		}
		result := DB.Model(&FpQuickCheck{}).Where("id = ? AND status = ?", rows[0].Id, FpQuickCheckStatusPending).
			Updates(map[string]any{"status": FpQuickCheckStatusRunning, "started_at": now, "heartbeat_at": now})
		if result.Error != nil {
			return nil, result.Error
		}
		if result.RowsAffected == 1 {
			rows[0].Status, rows[0].StartedAt, rows[0].HeartbeatAt = FpQuickCheckStatusRunning, now, now
			return &rows[0], nil
		}
	}
	return nil, nil
}

// UpdateFpQuickCheck writes the given columns of check id.
func UpdateFpQuickCheck(id int64, fields map[string]any) error {
	return UpdateFpQuickCheckTx(DB, id, fields)
}

// UpdateFpQuickCheckTx is UpdateFpQuickCheck with tx.
func UpdateFpQuickCheckTx(tx *gorm.DB, id int64, fields map[string]any) error {
	updates, err := fpUpdateColumns(&FpQuickCheck{}, fields)
	if err != nil {
		return err
	}
	return tx.Model(&FpQuickCheck{}).Where("id = ?", id).Updates(updates).Error
}

// FinishFpQuickCheck writes the end of a running check (fields include its
// status) unless it ended meanwhile (a cancel): it reports whether it wrote.
func FinishFpQuickCheck(id int64, fields map[string]any) (bool, error) {
	updates, err := fpUpdateColumns(&FpQuickCheck{}, fields)
	if err != nil {
		return false, err
	}
	result := DB.Model(&FpQuickCheck{}).Where("id = ? AND status = ?", id, FpQuickCheckStatusRunning).Updates(updates)
	return result.RowsAffected > 0, result.Error
}

// TouchFpQuickCheck writes the heartbeat of a running check with what it
// has spent so far (so a check whose runner stops is booked at least that)
// and returns its status, so a runner sees a cancel.
func TouchFpQuickCheck(id, now int64, requestsSent int, tokensUsed int64, costUSD float64) (string, error) {
	updates, err := fpUpdateColumns(&FpQuickCheck{}, map[string]any{"heartbeat_at": now, "requests_sent": requestsSent,
		"tokens_used": tokensUsed, "cost_usd": costUSD})
	if err != nil {
		return "", err
	}
	if err := DB.Model(&FpQuickCheck{}).Where("id = ? AND status = ?", id, FpQuickCheckStatusRunning).
		Updates(updates).Error; err != nil {
		return "", err
	}
	var statuses []string
	if err := DB.Model(&FpQuickCheck{}).Where("id = ?", id).Pluck("status", &statuses).Error; err != nil {
		return "", err
	}
	if len(statuses) == 0 {
		return "", gorm.ErrRecordNotFound
	}
	return statuses[0], nil
}

// CancelFpQuickCheck cancels a pending or running check; cancelled is false
// when it had already ended (or does not exist), and pending says that the
// cancelled check had not started, so no runner holds it. A check claimed
// between the two conditional updates is cancelled as running.
func CancelFpQuickCheck(id int64, now int64) (cancelled, pending bool, err error) {
	fields := map[string]any{"status": FpQuickCheckStatusCancelled, "finished_at": now}
	result := DB.Model(&FpQuickCheck{}).Where("id = ? AND status = ?", id, FpQuickCheckStatusPending).Updates(fields)
	if result.Error != nil || result.RowsAffected > 0 {
		return result.RowsAffected > 0, result.RowsAffected > 0, result.Error
	}
	result = DB.Model(&FpQuickCheck{}).Where("id = ? AND status = ?", id, FpQuickCheckStatusRunning).Updates(fields)
	return result.RowsAffected > 0, false, result.Error
}

// ReserveFpQuickCheckTx records with tx the budget day, price basis and
// reservation of a running check; false (nothing written) when the check
// is no longer running, e.g. cancelled right after its claim.
func ReserveFpQuickCheckTx(tx *gorm.DB, id, day int64, basis string, tokens int64, usd float64) (bool, error) {
	result := tx.Model(&FpQuickCheck{}).Where("id = ? AND status = ?", id, FpQuickCheckStatusRunning).
		Updates(map[string]any{"budget_day": day, "price_basis": basis, "reserved_tokens": tokens, "reserved_usd": usd})
	return result.RowsAffected > 0, result.Error
}

// CancelFpQuickChecksOfTargetTx cancels the pending and running checks of a
// target with tx (the target is being deleted).
func CancelFpQuickChecksOfTargetTx(tx *gorm.DB, targetID int64) error {
	return tx.Model(&FpQuickCheck{}).Where("target_id = ? AND status IN ?", targetID, fpQuickCheckActiveStatuses).
		Updates(map[string]any{"status": FpQuickCheckStatusCancelled, "finished_at": common.GetTimestamp()}).Error
}

// GetFpQuickCheck returns gorm.ErrRecordNotFound when id does not exist.
func GetFpQuickCheck(id int64) (*FpQuickCheck, error) {
	var check FpQuickCheck
	if err := DB.First(&check, "id = ?", id).Error; err != nil {
		return nil, err
	}
	return &check, nil
}

// FpQuickCheckFilter selects quick checks: by target (0 for all) and
// status ("" for all).
type FpQuickCheckFilter struct {
	TargetId int64
	Status   string
}

// ListFpQuickChecks pages through checks newest first.
func ListFpQuickChecks(filter FpQuickCheckFilter, start, num int) ([]FpQuickCheck, int64, error) {
	query := DB.Model(&FpQuickCheck{})
	if filter.TargetId > 0 {
		query = query.Where("target_id = ?", filter.TargetId)
	}
	if filter.Status != "" {
		query = query.Where("status = ?", filter.Status)
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	rows := []FpQuickCheck{}
	err := paginateFp(query.Order("id DESC"), start, num).Find(&rows).Error
	return rows, total, err
}

// ListFpQuickCheckSignals returns the id, target, status and signals of the
// checks among ids (one statement per 500 ids).
func ListFpQuickCheckSignals(ids []int64) ([]FpQuickCheck, error) {
	rows := []FpQuickCheck{}
	for start := 0; start < len(ids); start += fpEasyChunk {
		var chunk []FpQuickCheck
		if err := DB.Select("id", "target_id", "status", "signals").Where("id IN ?", ids[start:min(start+fpEasyChunk, len(ids))]).
			Find(&chunk).Error; err != nil {
			return nil, err
		}
		rows = append(rows, chunk...)
	}
	return rows, nil
}

// ListLatestFpQuickCheckIDs returns the id of the newest finished check per
// (target, path, channel) created since since: one GROUP BY, whatever the
// volume, so a key with no recent row is never dropped by newer rows of
// other keys. With targetIDs, only the checks of those targets (one
// statement per 500 targets).
func ListLatestFpQuickCheckIDs(since int64, targetIDs ...int64) ([]int64, error) {
	chunks := [][]int64{nil}
	if len(targetIDs) > 0 {
		chunks = nil
		for start := 0; start < len(targetIDs); start += fpEasyChunk {
			chunks = append(chunks, targetIDs[start:min(start+fpEasyChunk, len(targetIDs))])
		}
	}
	var ids []int64
	for _, targets := range chunks {
		query := DB.Model(&FpQuickCheck{}).Where("created_at >= ? AND status IN ?", since, fpQuickCheckFinishedStatuses)
		if targets != nil {
			query = query.Where("target_id IN ?", targets)
		}
		var chunk []int64
		if err := query.Group("target_id").Group("path").Group("channel_id").Pluck("MAX(id)", &chunk).Error; err != nil {
			return nil, err
		}
		ids = append(ids, chunk...)
	}
	slices.Sort(ids)
	return ids, nil
}

// ListLatestFpQuickReadingIDs returns the id of the newest succeeded
// site-path check per target created since since: one GROUP BY.
func ListLatestFpQuickReadingIDs(since int64) ([]int64, error) {
	var ids []int64
	err := DB.Model(&FpQuickCheck{}).Where("created_at >= ? AND status = ? AND path = ?", since, FpQuickCheckStatusSucceeded, FpQuickCheckPathSite).
		Group("target_id").Pluck("MAX(id)", &ids).Error
	slices.Sort(ids)
	return ids, err
}

// ListFpQuickChecksBrief returns the checks among ids without signals,
// ordered by id.
func ListFpQuickChecksBrief(ids []int64) ([]FpQuickCheck, error) {
	rows := []FpQuickCheck{}
	for start := 0; start < len(ids); start += fpEasyChunk {
		var chunk []FpQuickCheck
		if err := DB.Select(fpQuickCheckBriefColumns).Where("id IN ?", ids[start:min(start+fpEasyChunk, len(ids))]).
			Find(&chunk).Error; err != nil {
			return nil, err
		}
		rows = append(rows, chunk...)
	}
	slices.SortFunc(rows, func(a, b FpQuickCheck) int { return int(a.Id - b.Id) })
	return rows, nil
}

// ListActiveFpQuickChecks returns the pending and running checks without
// signals, oldest first.
func ListActiveFpQuickChecks() ([]FpQuickCheck, error) {
	rows := []FpQuickCheck{}
	err := DB.Select(fpQuickCheckBriefColumns).Where("status IN ?", fpQuickCheckActiveStatuses).Order("id").Find(&rows).Error
	return rows, err
}

// HasActiveFpQuickChecks reports whether any check is pending or running.
func HasActiveFpQuickChecks() (bool, error) {
	var ids []int64
	err := DB.Model(&FpQuickCheck{}).Where("status IN ?", fpQuickCheckActiveStatuses).Limit(1).Pluck("id", &ids).Error
	return len(ids) > 0, err
}

// ListActiveFpQuickChecksOfTargetsTx returns, read with tx, the id,
// target, path and channel of the pending and running checks of targetIDs
// (one statement per 500 targets).
func ListActiveFpQuickChecksOfTargetsTx(tx *gorm.DB, targetIDs []int64) ([]FpQuickCheck, error) {
	rows := []FpQuickCheck{}
	for start := 0; start < len(targetIDs); start += fpEasyChunk {
		var chunk []FpQuickCheck
		if err := tx.Select("id", "target_id", "path", "channel_id").
			Where("target_id IN ? AND status IN ?", targetIDs[start:min(start+fpEasyChunk, len(targetIDs))], fpQuickCheckActiveStatuses).
			Find(&chunk).Error; err != nil {
			return nil, err
		}
		rows = append(rows, chunk...)
	}
	return rows, nil
}

// ListStaleRunningFpQuickChecks returns the running checks whose heartbeat
// is older than before, without signals.
func ListStaleRunningFpQuickChecks(before int64) ([]FpQuickCheck, error) {
	rows := []FpQuickCheck{}
	err := DB.Omit("signals").Where("status = ? AND heartbeat_at < ?", FpQuickCheckStatusRunning, before).
		Order("id").Find(&rows).Error
	return rows, err
}

// ListUnsettledFinishedFpQuickChecks returns checks finished before
// before that hold a budget reservation not yet settled, at most limit (a
// runner that stopped between its end and its settlement).
func ListUnsettledFinishedFpQuickChecks(before int64, limit int) ([]FpQuickCheck, error) {
	rows := []FpQuickCheck{}
	err := DB.Where("status IN ? AND settled_at = ? AND budget_day > ? AND finished_at < ?", fpQuickCheckFinishedStatuses, 0, 0, before).
		Order("id").Limit(limit).Find(&rows).Error
	return rows, err
}

// SettleFpQuickCheckTx marks check id settled with tx; false when it was
// settled already, so the pool is booked once whoever settles it.
func SettleFpQuickCheckTx(tx *gorm.DB, id, now int64) (bool, error) {
	result := tx.Model(&FpQuickCheck{}).Where("id = ? AND settled_at = ?", id, 0).Update("settled_at", now)
	return result.RowsAffected > 0, result.Error
}

// HasFpQuickChecksOfDayTx reports, read with tx, whether checks of trigger
// were scheduled on the UTC day starting at dayStart.
func HasFpQuickChecksOfDayTx(tx *gorm.DB, dayStart int64, trigger string) (bool, error) {
	var ids []int64
	err := tx.Model(&FpQuickCheck{}).
		Where("trigger_kind = ? AND scheduled_at >= ? AND scheduled_at < ?", trigger, dayStart, dayStart+86400).
		Limit(1).Pluck("id", &ids).Error
	return len(ids) > 0, err
}

// fpQuickReadingColumns are the columns of the public readings: never
// signals.
var fpQuickReadingColumns = []string{"id", "target_id", "public_name", "finished_at", "verdict", "reading", "accuse_key",
	"strength", "claimed_model", "cost_usd", "trigger_kind"}

// fpQuickScheduleSlack is how long before its finish a check may have been
// scheduled (a check finishes within its day's plan, a manual one at once),
// so a read bounded on finished_at can use the (status, scheduled_at) index.
const fpQuickScheduleSlack = 2 * 86400

// ListFpQuickReadingsSince returns the succeeded site-path checks finished
// at or after since (the public readings), oldest first (finished_at, id),
// without signals: one statement whatever the number of names.
func ListFpQuickReadingsSince(since int64) ([]FpQuickCheck, error) {
	rows := []FpQuickCheck{}
	err := DB.Select(fpQuickReadingColumns).
		Where("status = ? AND path = ? AND scheduled_at >= ? AND finished_at >= ?", FpQuickCheckStatusSucceeded, FpQuickCheckPathSite,
			since-fpQuickScheduleSlack, since).
		Order("finished_at").Order("id").Find(&rows).Error
	return rows, err
}

// ListFpQuickReadingsOfNamesSince returns the succeeded site-path checks of
// names (compared by the database; the caller compares exactly) finished in
// [from, to), oldest first, without signals: one statement per 500 names.
func ListFpQuickReadingsOfNamesSince(names []string, from, to int64) ([]FpQuickCheck, error) {
	rows := []FpQuickCheck{}
	for start := 0; start < len(names); start += fpEasyChunk {
		var chunk []FpQuickCheck
		if err := DB.Select(fpQuickReadingColumns).
			Where("status = ? AND path = ? AND public_name IN ? AND scheduled_at >= ? AND finished_at >= ? AND finished_at < ?",
				FpQuickCheckStatusSucceeded, FpQuickCheckPathSite, names[start:min(start+fpEasyChunk, len(names))], from-fpQuickScheduleSlack, from, to).
			Find(&chunk).Error; err != nil {
			return nil, err
		}
		rows = append(rows, chunk...)
	}
	slices.SortFunc(rows, func(a, b FpQuickCheck) int {
		return cmp.Or(cmp.Compare(a.FinishedAt, b.FinishedAt), cmp.Compare(a.Id, b.Id))
	})
	return rows, nil
}

// FpQuickLastByName is the newest succeeded site-path check of a target and
// name, and its newest strong one (0 when none).
type FpQuickLastByName struct {
	TargetId    int64  `json:"target_id"`
	PublicName  string `json:"public_name"`
	LastSuccess int64  `json:"last_success"`
	LastStrong  int64  `json:"last_strong"`
}

// ListFpQuickLastByName returns per (target, name) the newest succeeded and
// the newest strong site-path check among the checks scheduled at or after
// since: one GROUP BY. The caller merges by exact name (a delete and re-add
// keeps a name's history under a new target id).
func ListFpQuickLastByName(since int64) ([]FpQuickLastByName, error) {
	return listFpQuickLastByNameTx(DB, since)
}

func listFpQuickLastByNameTx(tx *gorm.DB, since int64) ([]FpQuickLastByName, error) {
	rows := []FpQuickLastByName{}
	err := tx.Model(&FpQuickCheck{}).
		Select("target_id, public_name, MAX(finished_at) AS last_success, "+
			"MAX(CASE WHEN strength = ? THEN finished_at ELSE 0 END) AS last_strong", "strong").
		Where("status = ? AND path = ? AND scheduled_at >= ?", FpQuickCheckStatusSucceeded, FpQuickCheckPathSite, since).
		Group("target_id").Group("public_name").Scan(&rows).Error
	return rows, err
}

// CountFpQuickReadingsByNameSince counts the succeeded site-path checks per
// public name finished at or after since (one GROUP BY; the database groups
// the names, whose fold is unique among targets).
func CountFpQuickReadingsByNameSince(since int64) (map[string]int, error) {
	var rows []struct {
		PublicName string
		N          int
	}
	err := DB.Model(&FpQuickCheck{}).Select("public_name, COUNT(*) AS n").
		Where("status = ? AND path = ? AND scheduled_at >= ? AND finished_at >= ?", FpQuickCheckStatusSucceeded, FpQuickCheckPathSite,
			since-fpQuickScheduleSlack, since).
		Group("public_name").Scan(&rows).Error
	out := make(map[string]int, len(rows))
	for _, row := range rows {
		out[row.PublicName] += row.N
	}
	return out, err
}

// FpQuickCheckDuration is how long a succeeded site-path check of an audit
// group ran.
type FpQuickCheckDuration struct {
	AuditGroup string
	StartedAt  int64
	FinishedAt int64
}

// ListFpQuickCheckDurations returns the audit group, start and end of the
// newest limit succeeded site-path checks (one statement for every group).
func ListFpQuickCheckDurations(limit int) ([]FpQuickCheckDuration, error) {
	rows := []FpQuickCheckDuration{}
	err := DB.Model(&FpQuickCheck{}).Select("audit_group, started_at, finished_at").
		Where("status = ? AND path = ? AND started_at > ? AND finished_at >= started_at", FpQuickCheckStatusSucceeded, FpQuickCheckPathSite, 0).
		Order("id DESC").Limit(limit).Scan(&rows).Error
	return rows, err
}

// CountFpQuickCheckBacklog counts per audit group the pending site-path
// checks scheduled before dayStart (one GROUP BY): checks of earlier days
// that still wait for their turn.
func CountFpQuickCheckBacklog(dayStart int64) (map[string]int, error) {
	var rows []struct {
		AuditGroup string
		N          int
	}
	err := DB.Model(&FpQuickCheck{}).Select("audit_group, COUNT(*) AS n").
		Where("status = ? AND path = ? AND scheduled_at < ?", FpQuickCheckStatusPending, FpQuickCheckPathSite, dayStart).
		Group("audit_group").Scan(&rows).Error
	out := map[string]int{}
	for _, row := range rows {
		out[row.AuditGroup] = row.N
	}
	return out, err
}

// CountFpQuickChecksPlannedOfDay counts the scheduled checks (daily and
// confirm, of a target) of the UTC day starting at dayStart.
func CountFpQuickChecksPlannedOfDay(dayStart int64) (int64, error) {
	var n int64
	err := DB.Model(&FpQuickCheck{}).
		Where("trigger_kind IN ? AND target_id > ? AND scheduled_at >= ? AND scheduled_at < ?",
			[]string{FpQuickCheckTriggerDaily, FpQuickCheckTriggerConfirm}, 0, dayStart, dayStart+86400).
		Count(&n).Error
	return n, err
}

// HasScheduledFpQuickCheckTx reports, read with tx, whether any scheduled
// check (daily or confirm, of a target) was ever planned: false only before
// an install's first plan.
func HasScheduledFpQuickCheckTx(tx *gorm.DB) (bool, error) {
	var ids []int64
	err := tx.Model(&FpQuickCheck{}).
		Where("trigger_kind IN ? AND target_id > ?", []string{FpQuickCheckTriggerDaily, FpQuickCheckTriggerConfirm}, 0).
		Limit(1).Pluck("id", &ids).Error
	return len(ids) > 0, err
}

// DeleteFpQuickChecksBefore deletes up to limit finished checks created
// before cut and returns how many.
func DeleteFpQuickChecksBefore(cut int64, limit int) (int64, error) {
	var ids []int64
	if err := DB.Model(&FpQuickCheck{}).Where("created_at < ? AND status IN ?", cut, fpQuickCheckFinishedStatuses).
		Order("id").Limit(limit).Pluck("id", &ids).Error; err != nil || len(ids) == 0 {
		return 0, err
	}
	result := DB.Where("id IN ?", ids).Delete(&FpQuickCheck{})
	return result.RowsAffected, result.Error
}

// CountFpQuickChecksByStatus counts the checks per status (one GROUP BY).
func CountFpQuickChecksByStatus(statuses []string) (map[string]int64, error) {
	var rows []struct {
		Status string
		N      int64
	}
	err := DB.Model(&FpQuickCheck{}).Select("status, COUNT(*) AS n").Where("status IN ?", statuses).
		Group("status").Scan(&rows).Error
	counts := map[string]int64{}
	for _, row := range rows {
		counts[row.Status] = row.N
	}
	return counts, err
}

// ---------------------------------------------------------------------------
// Registration queue
// ---------------------------------------------------------------------------

// Registration queue statuses.
const (
	FpRegQueueQueued    = "queued"
	FpRegQueueStarting  = "starting"
	FpRegQueueStarted   = "started"
	FpRegQueueDropped   = "dropped"
	FpRegQueueCancelled = "cancelled"
)

// FpRegistrationQueue is a baseline registration root confirmed but that
// could not start yet because another registration was running. It holds
// the plan hash and options root confirmed; the starter re-plans and starts
// only when the hash still matches.
type FpRegistrationQueue struct {
	Id           int64   `json:"id" gorm:"primaryKey;autoIncrement"`
	ReferenceId  int64   `json:"reference_id" gorm:"type:bigint;not null;default:0;uniqueIndex:idx_fp_registration_queue_reference"`
	PlanHash     string  `json:"plan_hash" gorm:"type:varchar(64);not null;default:''"`
	Options      string  `json:"options" gorm:"type:text"`
	ConfirmedUsd float64 `json:"confirmed_usd" gorm:"column:confirmed_usd;not null;default:0"`
	Status       string  `json:"status" gorm:"type:varchar(16);not null;default:'';index:idx_fp_registration_queue_status,priority:1"`
	QueuedAt     int64   `json:"queued_at" gorm:"type:bigint;not null;default:0;index:idx_fp_registration_queue_status,priority:2"`
	QueuedBy     int     `json:"queued_by" gorm:"not null;default:0"`
	RunId        int64   `json:"run_id" gorm:"type:bigint;not null;default:0"`
	// Error is the JSON {"key","params"} of a common.Message.
	Error     string `json:"error" gorm:"type:text"`
	UpdatedAt int64  `json:"updated_at" gorm:"type:bigint;not null;default:0"`
}

func (FpRegistrationQueue) TableName() string { return "fp_registration_queue" }

func (q *FpRegistrationQueue) BeforeSave(*gorm.DB) error {
	q.Error = cleanFpText(q.Error)
	return requireFiniteFpColumns("fp_registration_queue", fpFloatColumn{"confirmed_usd", q.ConfirmedUsd})
}

// fpRegQueueStartingTimeout is how long a row may stay starting before the
// starter takes it for a node that stopped while starting it.
const fpRegQueueStartingTimeout int64 = 600

// ErrFpRegistrationQueueStarting holds the key of the refusal
// QueueFpRegistrations returns when a reference's row is being started,
// with the reference id as "id".
var ErrFpRegistrationQueueStarting = common.NewMessage("A registration of reference {{id}} is being started; try again in a few minutes")

// QueueFpRegistrations queues rows in one transaction. The existing row of
// a reference is replaced unless it is starting.
func QueueFpRegistrations(rows []FpRegistrationQueue, now int64) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		for i := range rows {
			var existing []FpRegistrationQueue
			if err := lockForUpdate(tx).Where("reference_id = ?", rows[i].ReferenceId).Limit(1).Find(&existing).Error; err != nil {
				return err
			}
			if len(existing) > 0 {
				if existing[0].Status == FpRegQueueStarting {
					return common.NewMessage(ErrFpRegistrationQueueStarting.Key, map[string]any{"id": rows[i].ReferenceId})
				}
				if err := tx.Where("id = ?", existing[0].Id).Delete(&FpRegistrationQueue{}).Error; err != nil {
					return err
				}
			}
			rows[i].Id = 0
			rows[i].Status, rows[i].QueuedAt, rows[i].UpdatedAt = FpRegQueueQueued, now, now
			if err := tx.Create(&rows[i]).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// RequeueStaleFpRegistrations moves rows starting for more than ten minutes
// back to queued (a node stopped while starting them).
func RequeueStaleFpRegistrations(now int64) (int64, error) {
	result := DB.Model(&FpRegistrationQueue{}).
		Where("status = ? AND updated_at < ?", FpRegQueueStarting, now-fpRegQueueStartingTimeout).
		Updates(map[string]any{"status": FpRegQueueQueued, "updated_at": now})
	return result.RowsAffected, result.Error
}

// ClaimNextFpRegistrationQueue claims the oldest queued row (queued_at,
// then id) by moving it to starting; (nil, nil) when none is queued.
func ClaimNextFpRegistrationQueue(now int64) (*FpRegistrationQueue, error) {
	for range 5 {
		var rows []FpRegistrationQueue
		if err := DB.Where("status = ?", FpRegQueueQueued).Order("queued_at").Order("id").Limit(1).Find(&rows).Error; err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			return nil, nil
		}
		result := DB.Model(&FpRegistrationQueue{}).Where("id = ? AND status = ?", rows[0].Id, FpRegQueueQueued).
			Updates(map[string]any{"status": FpRegQueueStarting, "updated_at": now})
		if result.Error != nil {
			return nil, result.Error
		}
		if result.RowsAffected == 1 {
			rows[0].Status, rows[0].UpdatedAt = FpRegQueueStarting, now
			return &rows[0], nil
		}
	}
	return nil, nil
}

// StartFpRegistrationQueueTx marks with tx a starting row started with the
// run id, in the transaction that creates the run, so a row is never
// started twice; false (nothing written) when the row is no longer
// starting.
func StartFpRegistrationQueueTx(tx *gorm.DB, id, runID, now int64) (bool, error) {
	result := tx.Model(&FpRegistrationQueue{}).Where("id = ? AND status = ?", id, FpRegQueueStarting).
		Updates(map[string]any{"status": FpRegQueueStarted, "run_id": runID, "error": "", "updated_at": now})
	return result.RowsAffected > 0, result.Error
}

// FinishFpRegistrationQueue records the outcome of a starting row: started
// with the run id, dropped with the message JSON, or queued again.
func FinishFpRegistrationQueue(id int64, status string, runID int64, errMsg string, now int64) error {
	return DB.Model(&FpRegistrationQueue{}).Where("id = ?", id).Updates(map[string]any{
		"status": status, "run_id": runID, "error": cleanFpText(errMsg), "updated_at": now,
	}).Error
}

// ListFpRegistrationQueue returns the queued and starting rows, and the
// rows dropped since droppedSince, oldest first.
func ListFpRegistrationQueue(droppedSince int64) ([]FpRegistrationQueue, error) {
	rows := []FpRegistrationQueue{}
	err := DB.Where("status IN ? OR (status = ? AND updated_at >= ?)",
		[]string{FpRegQueueQueued, FpRegQueueStarting}, FpRegQueueDropped, droppedSince).
		Order("queued_at").Order("id").Find(&rows).Error
	return rows, err
}

// CountFpRegistrationQueue counts the queued and starting rows and the
// rows dropped since droppedSince, per status (one GROUP BY).
func CountFpRegistrationQueue(droppedSince int64) (map[string]int64, error) {
	var rows []struct {
		Status string
		N      int64
	}
	err := DB.Model(&FpRegistrationQueue{}).Select("status, COUNT(*) AS n").
		Where("status IN ? OR (status = ? AND updated_at >= ?)", []string{FpRegQueueQueued, FpRegQueueStarting}, FpRegQueueDropped, droppedSince).
		Group("status").Scan(&rows).Error
	counts := map[string]int64{}
	for _, row := range rows {
		counts[row.Status] = row.N
	}
	return counts, err
}

// CancelFpRegistrationQueue cancels a queued row, or dismisses a dropped
// one; false when it is neither (started, starting, cancelled or gone).
func CancelFpRegistrationQueue(id int64, now int64) (bool, error) {
	result := DB.Model(&FpRegistrationQueue{}).Where("id = ? AND status IN ?", id, []string{FpRegQueueQueued, FpRegQueueDropped}).
		Updates(map[string]any{"status": FpRegQueueCancelled, "updated_at": now})
	return result.RowsAffected > 0, result.Error
}

// DismissDroppedFpRegistration cancels the dropped row of a reference
// whose registration was started again, so the console stops asking to
// confirm it again.
func DismissDroppedFpRegistration(referenceID, now int64) error {
	return DB.Model(&FpRegistrationQueue{}).Where("reference_id = ? AND status = ?", referenceID, FpRegQueueDropped).
		Updates(map[string]any{"status": FpRegQueueCancelled, "updated_at": now}).Error
}

// GetFpRegistrationQueue returns gorm.ErrRecordNotFound when id does not
// exist.
func GetFpRegistrationQueue(id int64) (*FpRegistrationQueue, error) {
	var row FpRegistrationQueue
	if err := DB.First(&row, "id = ?", id).Error; err != nil {
		return nil, err
	}
	return &row, nil
}

// HasQueuedFpRegistrations reports whether a row is queued or starting.
func HasQueuedFpRegistrations() (bool, error) {
	var ids []int64
	err := DB.Model(&FpRegistrationQueue{}).Where("status IN ?", []string{FpRegQueueQueued, FpRegQueueStarting}).
		Limit(1).Pluck("id", &ids).Error
	return len(ids) > 0, err
}

// DeleteEndedFpRegistrationQueueBefore deletes started, dropped and
// cancelled rows last updated before cut.
func DeleteEndedFpRegistrationQueueBefore(cut int64) (int64, error) {
	result := DB.Where("status IN ? AND updated_at < ?", []string{FpRegQueueStarted, FpRegQueueDropped, FpRegQueueCancelled}, cut).
		Delete(&FpRegistrationQueue{})
	return result.RowsAffected, result.Error
}

// ---------------------------------------------------------------------------
// Batched console reads
// ---------------------------------------------------------------------------

// fpBaselineMetaOmit are the large columns a meta read leaves out.
var fpBaselineMetaOmit = []string{"data", "calibration"}

// ListFpBaselinesMetaByKeysTx returns, read with tx, the baselines of
// exactly the given model keys in one of statuses, without data and
// calibration, newest first: one statement per 500 keys, the exact-key
// filter in Go (the SQL match is collated).
func ListFpBaselinesMetaByKeysTx(tx *gorm.DB, keys, statuses []string) ([]FpBaseline, error) {
	keys = uniqueFpStrings(keys)
	wanted := make(map[string]bool, len(keys))
	for _, key := range keys {
		wanted[key] = true
	}
	baselines := []FpBaseline{}
	for start := 0; start < len(keys); start += fpEasyChunk {
		var rows []FpBaseline
		if err := tx.Omit(fpBaselineMetaOmit...).Where("model_key IN ? AND status IN ?", keys[start:min(start+fpEasyChunk, len(keys))], statuses).
			Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			if wanted[row.ModelKey] {
				baselines = append(baselines, row)
			}
		}
	}
	slices.SortFunc(baselines, func(a, b FpBaseline) int { return int(b.Id - a.Id) })
	return baselines, nil
}

// GetFpBaselineDataByIDsTx returns the data column of the baselines among
// ids, read with tx, one statement per 500 ids.
func GetFpBaselineDataByIDsTx(tx *gorm.DB, ids []int64) (map[int64]LongText, error) {
	data := make(map[int64]LongText, len(ids))
	for start := 0; start < len(ids); start += fpEasyChunk {
		var rows []FpBaseline
		if err := tx.Select("id", "data").Where("id IN ?", ids[start:min(start+fpEasyChunk, len(ids))]).Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			data[row.Id] = row.Data
		}
	}
	return data, nil
}

// ListActiveFpAuditAccountsTx returns the active audit accounts, read with
// tx.
func ListActiveFpAuditAccountsTx(tx *gorm.DB) ([]FpAuditAccount, error) {
	accounts := []FpAuditAccount{}
	err := tx.Where("status = ?", FpAuditAccountStatusActive).Order("id").Find(&accounts).Error
	return accounts, err
}

// ListFpProbeBatchesByKeysTx returns, read with tx, the batch metadata (no
// content) of exactly the given model keys, layers and statuses: one
// statement per 500 keys, the exact-key filter in Go.
func ListFpProbeBatchesByKeysTx(tx *gorm.DB, keys, layers, statuses []string) ([]FpProbeBatch, error) {
	keys = uniqueFpStrings(keys)
	wanted := make(map[string]bool, len(keys))
	for _, key := range keys {
		wanted[key] = true
	}
	batches := []FpProbeBatch{}
	for start := 0; start < len(keys); start += fpEasyChunk {
		var rows []FpProbeBatch
		if err := tx.Omit("content").Where("model_key IN ? AND layer IN ? AND status IN ?",
			keys[start:min(start+fpEasyChunk, len(keys))], layers, statuses).Order("id").Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			if wanted[row.ModelKey] {
				batches = append(batches, row)
			}
		}
	}
	return batches, nil
}

// ListFpAuditTargetsByPublicNames returns the targets whose public name, or
// its fold, matches one of names (one statement per 500 names): the caller
// sees exact and folded matches and decides.
func ListFpAuditTargetsByPublicNames(names []string) ([]FpAuditTarget, error) {
	names = uniqueFpStrings(names)
	folds := make([]string, len(names))
	for i, name := range names {
		folds[i] = fpFoldedKeyHash(name)
	}
	targets := []FpAuditTarget{}
	for start := 0; start < len(names); start += fpEasyChunk {
		end := min(start+fpEasyChunk, len(names))
		var rows []FpAuditTarget
		if err := DB.Where("public_name_fold IN ? OR model_key_fold IN ?", folds[start:end], folds[start:end]).
			Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			if !slices.ContainsFunc(targets, func(t FpAuditTarget) bool { return t.Id == row.Id }) {
				targets = append(targets, row)
			}
		}
	}
	return targets, nil
}

// FpFoldedKeyHash is the fold hash a unique index of fp_audit_targets
// compares (exported for the bulk add, which checks folds in memory).
func FpFoldedKeyHash(key string) string { return fpFoldedKeyHash(key) }

// InsertFpAuditTargetsTx inserts new targets with tx in one statement (the
// caller chunks them), setting the timestamps and fold hashes. A unique
// index conflict fails the whole statement.
func InsertFpAuditTargetsTx(tx *gorm.DB, targets []FpAuditTarget) error {
	if len(targets) == 0 {
		return nil
	}
	now := common.GetTimestamp()
	for i := range targets {
		if targets[i].PublicName == "" {
			targets[i].PublicName = targets[i].ModelKey
		}
		if targets[i].CreatedAt == 0 {
			targets[i].CreatedAt = now
		}
		targets[i].UpdatedAt = now
	}
	return tx.Create(&targets).Error
}

// EnableFpAuditTargetsTx enables the pending targets among ids with tx and
// clears their pending flag; it returns how many rows changed.
func EnableFpAuditTargetsTx(tx *gorm.DB, ids []int64) (int64, error) {
	var changed int64
	for start := 0; start < len(ids); start += fpEasyChunk {
		result := tx.Model(&FpAuditTarget{}).Where("id IN ? AND pending_enable = ?", ids[start:min(start+fpEasyChunk, len(ids))], true).
			Updates(map[string]any{"enabled": true, "pending_enable": false, "updated_at": common.GetTimestamp()})
		if result.Error != nil {
			return changed, result.Error
		}
		changed += result.RowsAffected
	}
	return changed, nil
}

// SetFpAuditTargetsQuickCheck writes quick_check of the targets among ids
// (one statement per 500 ids).
func SetFpAuditTargetsQuickCheck(ids []int64, quickCheck bool) error {
	for start := 0; start < len(ids); start += fpEasyChunk {
		if err := DB.Model(&FpAuditTarget{}).Where("id IN ?", ids[start:min(start+fpEasyChunk, len(ids))]).
			Updates(map[string]any{"quick_check": quickCheck, "updated_at": common.GetTimestamp()}).Error; err != nil {
			return err
		}
	}
	return nil
}

// DisableFpAuditTargets switches deep comparison off for the targets among
// ids and ends their wait for a baseline (one statement per 500 ids).
func DisableFpAuditTargets(ids []int64) error {
	for start := 0; start < len(ids); start += fpEasyChunk {
		if err := DB.Model(&FpAuditTarget{}).Where("id IN ?", ids[start:min(start+fpEasyChunk, len(ids))]).
			Updates(map[string]any{"enabled": false, "pending_enable": false, "updated_at": common.GetTimestamp()}).Error; err != nil {
			return err
		}
	}
	return nil
}

// BackfillFpAuditTargetQuickCheckTx switches quick checks on, with tx, for
// the targets older than the quick_check column (NULL): quick check is the
// default audit. A stored false (root unchecked it) is kept, and every save
// writes the column, so a second run changes nothing.
func BackfillFpAuditTargetQuickCheckTx(tx *gorm.DB) error {
	return tx.Session(&gorm.Session{SkipDefaultTransaction: true}).Model(&FpAuditTarget{}).
		Where("quick_check IS NULL").UpdateColumn("quick_check", true).Error
}

// CountFpBaselinesByStatus counts the baselines per status (one GROUP BY).
func CountFpBaselinesByStatus(statuses []string) (map[string]int64, error) {
	var rows []struct {
		Status string
		N      int64
	}
	err := DB.Model(&FpBaseline{}).Select("status, COUNT(*) AS n").Where("status IN ?", statuses).
		Group("status").Scan(&rows).Error
	counts := map[string]int64{}
	for _, row := range rows {
		counts[row.Status] = row.N
	}
	return counts, err
}

// FpProbeTokenSum is the reported input and output tokens of the probe
// results of one run, layer and source: sums and counts of the rows that
// reported a positive count.
type FpProbeTokenSum struct {
	RunId  int64
	Layer  string
	Source string
	InSum  int64
	InN    int64
	OutSum int64
	OutN   int64
}

// SumFpProbeResultTokensByRuns sums the reported tokens of the probe results
// of runIDs per run, layer and source: one GROUP BY per 500 runs.
func SumFpProbeResultTokensByRuns(runIDs []int64) ([]FpProbeTokenSum, error) {
	sums := []FpProbeTokenSum{}
	for start := 0; start < len(runIDs); start += fpEasyChunk {
		var rows []FpProbeTokenSum
		err := DB.Model(&FpProbeResult{}).
			Select("run_id, layer, source, "+
				"SUM(CASE WHEN input_tokens > 0 THEN input_tokens ELSE 0 END) AS in_sum, "+
				"SUM(CASE WHEN input_tokens > 0 THEN 1 ELSE 0 END) AS in_n, "+
				"SUM(CASE WHEN output_tokens > 0 THEN output_tokens ELSE 0 END) AS out_sum, "+
				"SUM(CASE WHEN output_tokens > 0 THEN 1 ELSE 0 END) AS out_n").
			Where("run_id IN ?", runIDs[start:min(start+fpEasyChunk, len(runIDs))]).
			Group("run_id").Group("layer").Group("source").Scan(&rows).Error
		if err != nil {
			return nil, err
		}
		sums = append(sums, rows...)
	}
	return sums, nil
}

// uniqueFpStrings drops empty and repeated values, keeping the first order.
func uniqueFpStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, v := range values {
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

// TrimFpNames trims names and drops empty and repeated ones, keeping the
// first order.
func TrimFpNames(names []string) []string {
	trimmed := make([]string, len(names))
	for i, name := range names {
		trimmed[i] = strings.TrimSpace(name)
	}
	return uniqueFpStrings(trimmed)
}
