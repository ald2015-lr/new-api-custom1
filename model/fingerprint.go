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
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"

	"golang.org/x/text/cases"
	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Tables of the model fingerprint audit. They live in the main database and
// follow these rules so that SQLite, MySQL and PostgreSQL behave alike:
//   - timestamps are unix seconds in bigint columns, set by the code;
//   - JSON is stored as text (LongText where it can pass 64 KiB on MySQL);
//   - there are no association tags, so AutoMigrate creates no foreign keys;
//     rows refer to each other through plain id columns;
//   - columns that hold model names and appear in an index are varchar(128);
//   - floating point columns hold finite numbers only (MySQL rejects NaN and
//     infinities), which the BeforeSave hooks and the update helpers check;
//   - text derived from upstream answers is cleaned of NUL bytes and invalid
//     UTF-8, which MySQL and PostgreSQL refuse to store.
//
// A log_index column is -1 until the row's entry is appended to the
// transparency log. Because -1 is a column default, a Create that leaves the
// field at its zero value stores -1; write a real index (0 included) with an
// update.

// FpLogIndexNone is the log_index of a row not yet in the transparency log.
const FpLogIndexNone int64 = -1

// Method version statuses.
const (
	FpMethodStatusActive     = "active"
	FpMethodStatusSuperseded = "superseded"
)

// Reference roles. A discriminator reference only answers as a substitute
// for other references; it is never audited itself.
const (
	FpReferenceRoleReference     = "reference"
	FpReferenceRoleDiscriminator = "discriminator"
)

// Baseline statuses. A partial baseline comes from a registration that did
// not build every layer an audit needs (L1, KBF and FC); it is kept for
// inspection but never becomes active or supersedes another baseline.
const (
	FpBaselineStatusBuilding   = "building"
	FpBaselineStatusActive     = "active"
	FpBaselineStatusPartial    = "partial"
	FpBaselineStatusSuperseded = "superseded"
	FpBaselineStatusStale      = "stale"
	FpBaselineStatusFailed     = "failed"
)

// Probe batch statuses, in lifecycle order. A discarded batch is a draft that
// a baseline rebuild replaced: it is terminal, never committed and never
// public, and its row is kept for the run that created it.
const (
	FpBatchStatusDraft     = "draft"
	FpBatchStatusCommitted = "committed"
	FpBatchStatusActive    = "active"
	FpBatchStatusRetired   = "retired"
	FpBatchStatusRevealed  = "revealed"
	FpBatchStatusDiscarded = "discarded"
)

// FpRunKindBaseline is the kind of a baseline registration run.
const FpRunKindBaseline = "baseline"

// Run kinds of the audits and of the runs that prepare registration data.
// e2e, confirm and channel runs audit a model; a drift run checks a baseline
// against its reference; lineup_pool and framing runs only collect data.
const (
	FpRunKindE2E        = "e2e"
	FpRunKindConfirm    = "confirm"
	FpRunKindChannel    = "channel"
	FpRunKindDrift      = "drift"
	FpRunKindLineupPool = "lineup_pool"
	FpRunKindFraming    = "framing"
)

// Run statuses.
const (
	FpRunStatusPending   = "pending"
	FpRunStatusRunning   = "running"
	FpRunStatusSucceeded = "succeeded"
	FpRunStatusFailed    = "failed"
	FpRunStatusCancelled = "cancelled"
)

// fpRunFinishedStatuses are the statuses of a run that has ended.
var fpRunFinishedStatuses = []string{FpRunStatusSucceeded, FpRunStatusFailed, FpRunStatusCancelled}

// fpRunActiveStatuses are the statuses of a run that has not ended.
var fpRunActiveStatuses = []string{FpRunStatusPending, FpRunStatusRunning}

// fpLoggedRunKinds are the run kinds that get a transparency log entry once
// they have sent a probe: audit entries for e2e, confirm and channel runs, a
// drift entry for drift runs.
var fpLoggedRunKinds = []string{FpRunKindE2E, FpRunKindConfirm, FpRunKindChannel, FpRunKindDrift}

// Audit paths of FpRun.Path and FpModelStatus.Path. Drift and framing runs
// call only the reference, on the reference path.
const (
	FpPathE2E       = "e2e"
	FpPathChannel   = "channel"
	FpPathReference = "reference"
)

// Network policies of an end-to-end run (FpRun.NetworkPolicy). A lab run
// never reaches public state and never blocks a batch reveal.
const (
	FpNetworkPolicyPublic            = "public"
	FpNetworkPolicyPrivateResolution = "private_resolution"
	FpNetworkPolicyLab               = "lab"
)

// Trigger kinds of a run (FpRun.TriggerKind, public in the audit entry).
const (
	FpTriggerScheduled    = "scheduled"
	FpTriggerManual       = "manual"
	FpTriggerReject       = "reject"
	FpTriggerConfirmRetry = "confirm_retry"
	FpTriggerEAlarm       = "e_alarm"
	FpTriggerPassive      = "passive"
	FpTriggerL1Flag       = "l1_flag"
	FpTriggerL0Flag       = "l0_flag"
	FpTriggerPending      = "pending"
	FpTriggerInconsistent = "inconsistent"
	FpTriggerDaily        = "daily"
	FpTriggerEval         = "eval"
	// FpTriggerReviewRecheck: a drift check of the baseline a review was
	// opened against, queued before the review's confirm (the review
	// re-check guard of the audit suite).
	FpTriggerReviewRecheck = "review_recheck"
)

// Benjamini–Hochberg states of a run (FpRun.BhState); empty until the
// monitor step has run.
const (
	FpBHStateNone                 = "none"
	FpBHStateHard                 = "hard"
	FpBHStateProvisionalDiscovery = "provisional_discovery"
	FpBHStateProvisionalDismissed = "provisional_dismissed"
	FpBHStateDiscovery            = "discovery"
	FpBHStateDismissed            = "dismissed"
)

// Statuses of one request of a run (FpRunRequest.Status).
const (
	FpRunRequestStatusPlanned  = "planned"
	FpRunRequestStatusSent     = "sent"
	FpRunRequestStatusAnswered = "answered"
	FpRunRequestStatusFailed   = "failed"
	FpRunRequestStatusSkipped  = "skipped"
)

// Roles of a request slot (FpRunRequest.SlotRole).
const (
	FpSlotRoleAudited   = "audited"
	FpSlotRoleFiller    = "filler"
	FpSlotRoleReference = "reference"
)

// Usage states of one request (FpRunRequest.UsageState): the upstream
// reported usage, reported none, reported a relayed 0/0 that means "no data",
// or the request got no answer.
const (
	FpUsageReported = "reported"
	FpUsageMissing  = "missing"
	FpUsageZeroed   = "zeroed"
	FpUsageNone     = "none"
)

// Budget pools (FpBudgetDay.Pool) and the budget lines a run is charged to
// (FpRun.BudgetLine and the keys of FpBudgetDay.LineTotals). The lines
// effort_pin and long_context of the e2e pool stay reserved and undefined:
// the effort-pin and long-context checks are decided not now (decision 5).
const (
	FpBudgetPoolE2E          = "e2e"
	FpBudgetPoolReference    = "reference"
	FpBudgetPoolRegistration = "registration"
	// FpBudgetPoolQuick is the pool of the key-less quick checks, charged
	// on line FpBudgetLineQuickCheck.
	FpBudgetPoolQuick = "quick"

	FpBudgetLineE2E         = "e2e"
	FpBudgetLineConfirm     = "confirm"
	FpBudgetLineChannelDiag = "channel_diag"
	FpBudgetLineDrift       = "drift"
	FpBudgetLineLineupPool  = "lineup_pool"
	FpBudgetLineFraming     = "framing"
	FpBudgetLineQuickCheck  = "quick_check"
)

// FpBaselineStaleReasonDriftReject is the stale reason of a baseline whose
// drift check rejected it.
const FpBaselineStaleReasonDriftReject = "drift_reject"

// Model status reasons (FpModelStatus.Reason): the reasons that
// judge.NextModelState gives for each state. While the audited baseline is
// stale the reason is FpModelStatusReasonBaselineStale (public text
// "证据不足：基准待更新").
const (
	FpModelStatusReasonConfirmedReject     = "confirmed_reject"
	FpModelStatusReasonIncidentOpen        = "incident_open"
	FpModelStatusReasonAwaitingClearPasses = "awaiting_clear_passes"
	FpModelStatusReasonBaselineStale       = "baseline_stale"
	FpModelStatusReasonReviewPending       = "review_pending"
	FpModelStatusReasonReviewUnconfirmed   = "review_unconfirmed"
	FpModelStatusReasonPassesInWindow      = "passes_in_window"
	FpModelStatusReasonTooFewPasses        = "too_few_passes"
)

// Audit account statuses.
const (
	FpAuditAccountStatusActive  = "active"
	FpAuditAccountStatusRetired = "retired"
)

// Token framing statuses.
const (
	FpTokenFramingStatusActive     = "active"
	FpTokenFramingStatusSuperseded = "superseded"
	FpTokenFramingStatusInvalid    = "invalid"
)

// Actions recorded on a passive alarm (FpPassiveAlarm.Action); empty until
// the alarm has been handled.
const (
	FpPassiveActionFlagOnly        = "flag_only"
	FpPassiveActionBaselineStale   = "baseline_stale"
	FpPassiveActionTargetSkipped   = "target_skipped"
	FpPassiveActionCooldown        = "cooldown"
	FpPassiveActionCapped          = "capped"
	FpPassiveActionConfirmEnqueued = "confirm_enqueued"
	FpPassiveActionConfirmJoined   = "confirm_joined"
	FpPassiveActionEnqueueFailed   = "enqueue_failed"
)

// fpAdminNoticeSubjectSize is the width of fp_admin_notices.subject; a longer
// subject is stored as its SHA-256 (fpAdminNoticeSubject).
const fpAdminNoticeSubjectSize = 160

// Values of FpProbeResult.Match, and of its token columns when the upstream
// did not report the count.
const (
	FpMatchNotApplicable int8 = -1
	FpMatchNo            int8 = 0
	FpMatchYes           int8 = 1
	FpTokensMissing           = -1
)

// fpProbeResultInsertBatchSize keeps one INSERT well below the bind
// parameter limits of every supported database.
const fpProbeResultInsertBatchSize = 500

// ErrFpReferenceBaselineInUse and ErrFpReferenceRunActive hold the keys of
// the refusals DeleteFpReference returns, with the reference id as "id" and
// the blocking baseline ("baseline") or run ("run").
var (
	ErrFpReferenceBaselineInUse = common.NewMessage("Reference {{id}} cannot be deleted: baseline #{{baseline}} is built from it")
	ErrFpReferenceRunActive     = common.NewMessage("Reference {{id}} cannot be deleted: run #{{run}} has not finished")
)

// ErrFpAuditTargetDeleteBusy holds the key of the refusal DeleteFpAuditTarget
// returns while a run of the target has not finished: parameters "id",
// "name" (the public name) and "run" (the oldest such run).
var ErrFpAuditTargetDeleteBusy = common.NewMessage("Site name {{name}} cannot be deleted: run #{{run}} has not finished")

// ErrFpReferenceTaken holds the key of the refusal SaveFpReference returns
// when the model (parameter "model", the stored key) already has a
// reference from the source (parameter "source").
var ErrFpReferenceTaken = common.NewMessage("A reference for model {{model}} from source {{source}} already exists")

// ErrFpAuditTargetBusy holds the key of the refusal DeleteFpAuditTarget, and
// UpdateFpAuditTarget for a new model key, return, with the target id as
// parameter "id", while a pending or running run audits the target.
var ErrFpAuditTargetBusy = common.NewMessage("Audit target {{id}} has active runs")

// ErrFpAuditAccountGroupTaken holds the key of the refusal returned, with the
// group as parameter "group", when the group already has an active audit
// account.
var ErrFpAuditAccountGroupTaken = common.NewMessage("An active audit account already exists for group {{group}}")

// ErrFpAuditTargetModelTaken and ErrFpAuditTargetPublicNameTaken hold the
// keys of the refusals CreateFpAuditTarget and UpdateFpAuditTarget return
// when another target has the model key (parameter "model") or the public
// name (parameter "name"), up to case, accents, compatibility forms and
// trailing spaces; the parameter is the other target's value.
var (
	ErrFpAuditTargetModelTaken      = common.NewMessage("An audit target already exists for model {{model}}")
	ErrFpAuditTargetPublicNameTaken = common.NewMessage("An audit target already uses the public name {{name}}")
)

// ErrFpAuditTargetModelRecorded holds the key of the refusal
// CreateFpAuditTarget and UpdateFpAuditTarget return when the target's
// model key (parameter "model") differs from the key of a status row,
// reference or baseline (parameter "other") only in case, accents,
// compatibility forms or trailing spaces: MySQL's default collations would
// give both keys the same rows.
var ErrFpAuditTargetModelRecorded = common.NewMessage("Model {{model}} differs only in case, accents or spacing from the fingerprinted model {{other}}")

// FpMethodVersion is one pre-registered version of the audit method: the
// thresholds, test names and probe suite that every audit run under it uses.
// At most one version is active; audits started before a newer version is
// activated keep the version they started with.
type FpMethodVersion struct {
	Id      int64  `json:"id" gorm:"primaryKey;autoIncrement"`
	Version string `json:"version" gorm:"type:varchar(32);not null;uniqueIndex:idx_fp_method_versions_version"`
	// SuiteHash is the hex SHA-256 of Definition.
	SuiteHash string `json:"suite_hash" gorm:"type:varchar(64);not null;default:''"`
	// Definition is the canonical JSON of the method definition.
	Definition  LongText `json:"definition"`
	Thresholds  string   `json:"thresholds" gorm:"type:text"`
	Status      string   `json:"status" gorm:"type:varchar(16);not null;default:''"`
	ActivatedAt int64    `json:"activated_at" gorm:"type:bigint;not null;default:0"`
	CreatedAt   int64    `json:"created_at" gorm:"type:bigint;not null;default:0"`
	LogIndex    int64    `json:"log_index" gorm:"type:bigint;not null;default:-1"`
}

func (FpMethodVersion) TableName() string { return "fp_method_versions" }

// FpReference is a reference source of one model: the upstream that answers
// as the genuine model when a baseline is registered. The API key is stored
// sealed in APIKeyEnc and never leaves the server.
type FpReference struct {
	Id         int64  `json:"id" gorm:"primaryKey;autoIncrement"`
	ModelKey   string `json:"model_key" gorm:"type:varchar(128);not null;uniqueIndex:idx_fp_references_model_source,priority:1"`
	SourceType string `json:"source_type" gorm:"type:varchar(16);not null;uniqueIndex:idx_fp_references_model_source,priority:2"`
	Vendor     string `json:"vendor" gorm:"type:varchar(16);not null;default:''"`
	Protocol   string `json:"protocol" gorm:"type:varchar(32);not null;default:''"`
	ChannelId  int    `json:"channel_id" gorm:"not null;default:0"`
	BaseURL    string `json:"base_url" gorm:"column:base_url;type:varchar(255);not null;default:''"`
	APIKeyEnc  string `json:"-" gorm:"column:api_key_enc;type:text"`
	// ProviderOnly is a JSON array of upstream provider names a router must
	// stay on (see GetProviderOnly).
	ProviderOnly string `json:"provider_only" gorm:"type:text"`
	// ParamsProfile is the JSON request parameter profile of this source.
	ParamsProfile   string  `json:"params_profile" gorm:"type:text"`
	PriceInputPerM  float64 `json:"price_input_per_m" gorm:"column:price_input_per_m;not null;default:0"`
	PriceOutputPerM float64 `json:"price_output_per_m" gorm:"column:price_output_per_m;not null;default:0"`
	Role            string  `json:"role" gorm:"type:varchar(16);not null;default:''"`
	// DiscriminatorIds is a JSON array of the FpReference ids that answer as
	// substitutes for this model (see GetDiscriminatorIDs).
	DiscriminatorIds string `json:"discriminator_ids" gorm:"type:text"`
	Enabled          bool   `json:"enabled" gorm:"not null"`
	CreatedAt        int64  `json:"created_at" gorm:"type:bigint;not null;default:0"`
	UpdatedAt        int64  `json:"updated_at" gorm:"type:bigint;not null;default:0"`
}

func (FpReference) TableName() string { return "fp_references" }

func (r *FpReference) BeforeSave(*gorm.DB) error {
	return requireFiniteFpColumns("fp_references",
		fpFloatColumn{"price_input_per_m", r.PriceInputPerM},
		fpFloatColumn{"price_output_per_m", r.PriceOutputPerM})
}

// GetProviderOnly decodes ProviderOnly; an empty column is an empty list.
func (r *FpReference) GetProviderOnly() ([]string, error) {
	var providers []string
	if r.ProviderOnly == "" {
		return providers, nil
	}
	err := common.UnmarshalJsonStr(r.ProviderOnly, &providers)
	return providers, err
}

// SetProviderOnly stores providers as a JSON array.
func (r *FpReference) SetProviderOnly(providers []string) error {
	if providers == nil {
		providers = []string{}
	}
	data, err := common.Marshal(providers)
	if err != nil {
		return err
	}
	r.ProviderOnly = string(data)
	return nil
}

// GetDiscriminatorIDs decodes DiscriminatorIds; an empty column is an empty
// list.
func (r *FpReference) GetDiscriminatorIDs() ([]int64, error) {
	var ids []int64
	if r.DiscriminatorIds == "" {
		return ids, nil
	}
	err := common.UnmarshalJsonStr(r.DiscriminatorIds, &ids)
	return ids, err
}

// SetDiscriminatorIDs stores ids as a JSON array.
func (r *FpReference) SetDiscriminatorIDs(ids []int64) error {
	if ids == nil {
		ids = []int64{}
	}
	data, err := common.Marshal(ids)
	if err != nil {
		return err
	}
	r.DiscriminatorIds = string(data)
	return nil
}

// FpBaseline is the registered behaviour of one reference source under one
// method version. Data holds the JSON baseline (L1 vector, KBF item ids and
// self-agreement, FC distributions, ...); Calibration the JSON calibration
// report. Both can be large: list queries leave them out.
type FpBaseline struct {
	Id                int64    `json:"id" gorm:"primaryKey;autoIncrement"`
	ReferenceId       int64    `json:"reference_id" gorm:"type:bigint;not null;default:0;index:idx_fp_baselines_reference"`
	ModelKey          string   `json:"model_key" gorm:"type:varchar(128);not null;default:'';index:idx_fp_baselines_model_source_status,priority:1"`
	SourceType        string   `json:"source_type" gorm:"type:varchar(16);not null;default:'';index:idx_fp_baselines_model_source_status,priority:2"`
	MethodVersion     string   `json:"method_version" gorm:"type:varchar(32);not null;default:''"`
	CapturedAt        int64    `json:"captured_at" gorm:"type:bigint;not null;default:0"`
	SampleCount       int      `json:"sample_count" gorm:"not null;default:0"`
	Status            string   `json:"status" gorm:"type:varchar(16);not null;default:'';index:idx_fp_baselines_model_source_status,priority:3"`
	Data              LongText `json:"data"`
	Calibration       LongText `json:"calibration"`
	RegistrationRunId int64    `json:"registration_run_id" gorm:"type:bigint;not null;default:0"`
	CreatedAt         int64    `json:"created_at" gorm:"type:bigint;not null;default:0"`
	LogIndex          int64    `json:"log_index" gorm:"type:bigint;not null;default:-1"`
	// VerifiedAt is the last passed drift check (0 = never; freshness then
	// counts from CapturedAt). DriftRunId is the last drift run.
	VerifiedAt int64 `json:"verified_at" gorm:"type:bigint;not null;default:0"`
	DriftRunId int64 `json:"drift_run_id" gorm:"type:bigint;not null;default:0"`
	// StaleAt and StaleReason are written with the stale transition.
	StaleAt     int64  `json:"stale_at" gorm:"type:bigint;not null;default:0"`
	StaleReason string `json:"stale_reason" gorm:"type:varchar(64);not null;default:''"`
}

func (FpBaseline) TableName() string { return "fp_baselines" }

// FpProbeBatch is a batch of secret probe items. Content is the sealed JSON
// batch until the batch is revealed and plaintext JSON afterwards
// (ContentEncrypted tells which); it is never serialized to API responses
// and list queries leave it out.
type FpProbeBatch struct {
	Id      int64  `json:"id" gorm:"primaryKey;autoIncrement"`
	BatchId string `json:"batch_id" gorm:"type:varchar(32);not null;uniqueIndex:idx_fp_probe_batches_batch_id"`
	Layer   string `json:"layer" gorm:"type:varchar(16);not null;default:'';index:idx_fp_probe_batches_lookup,priority:2"`
	// ModelKey is the reference model of a per-model bank (KBF, FC); it is
	// empty for a shared batch.
	ModelKey   string `json:"model_key" gorm:"type:varchar(128);not null;default:'';index:idx_fp_probe_batches_lookup,priority:1"`
	BaselineId int64  `json:"baseline_id" gorm:"type:bigint;not null;default:0"`
	ItemCount  int    `json:"item_count" gorm:"not null;default:0"`
	// MerkleRoot is the hex RFC 6962 root over the batch items.
	MerkleRoot       string   `json:"merkle_root" gorm:"type:varchar(64);not null;default:''"`
	Status           string   `json:"status" gorm:"type:varchar(16);not null;default:'';index:idx_fp_probe_batches_lookup,priority:3"`
	Uses             int      `json:"uses" gorm:"not null;default:0"`
	CreatedAt        int64    `json:"created_at" gorm:"type:bigint;not null;default:0"`
	CommittedAt      int64    `json:"committed_at" gorm:"type:bigint;not null;default:0"`
	ActivatedAt      int64    `json:"activated_at" gorm:"type:bigint;not null;default:0"`
	RetiredAt        int64    `json:"retired_at" gorm:"type:bigint;not null;default:0"`
	RevealedAt       int64    `json:"revealed_at" gorm:"type:bigint;not null;default:0"`
	Content          LongText `json:"-"`
	ContentEncrypted bool     `json:"content_encrypted" gorm:"not null"`
	CommitLogIndex   int64    `json:"commit_log_index" gorm:"type:bigint;not null;default:-1"`
	RevealLogIndex   int64    `json:"reveal_log_index" gorm:"type:bigint;not null;default:-1"`
	// MaxUses, MaxDays and RevealDelayDays are the limits the batch was
	// committed under (copied from the active method at commit); 0 before
	// the commit, and 0 means the method's value applies.
	MaxUses         int `json:"max_uses" gorm:"not null;default:0"`
	MaxDays         int `json:"max_days" gorm:"not null;default:0"`
	RevealDelayDays int `json:"reveal_delay_days" gorm:"not null;default:0"`
	// ReviewedAt and ReviewedBy record the human spot check of a LINEUP
	// batch (0 = not reviewed).
	ReviewedAt int64 `json:"reviewed_at" gorm:"type:bigint;not null;default:0"`
	ReviewedBy int   `json:"reviewed_by" gorm:"not null;default:0"`
}

func (FpProbeBatch) TableName() string { return "fp_probe_batches" }

// FpRun is one audit or registration run. ChannelId is never serialized:
// public data names channels only by an anonymous label.
type FpRun struct {
	Id            int64  `json:"id" gorm:"primaryKey;autoIncrement"`
	Kind          string `json:"kind" gorm:"type:varchar(16);not null;default:'';index:idx_fp_runs_kind_status,priority:1"`
	Path          string `json:"path" gorm:"type:varchar(16);not null;default:''"`
	ModelKey      string `json:"model_key" gorm:"type:varchar(128);not null;default:'';index:idx_fp_runs_model_started,priority:1"`
	ReferenceId   int64  `json:"reference_id" gorm:"type:bigint;not null;default:0"`
	ChannelId     int    `json:"-" gorm:"not null;default:0"`
	RunnerId      string `json:"runner_id" gorm:"type:varchar(64);not null;default:''"`
	TargetHost    string `json:"target_host" gorm:"type:varchar(255);not null;default:''"`
	UserId        int    `json:"user_id" gorm:"not null;default:0"`
	MethodVersion string `json:"method_version" gorm:"type:varchar(32);not null;default:''"`
	BaselineId    int64  `json:"baseline_id" gorm:"type:bigint;not null;default:0"`
	// BatchIds is a JSON array of FpProbeBatch.BatchId values; a
	// registration with small batches can list thousands, past the 64 KiB
	// of a MySQL text column.
	BatchIds     LongText `json:"batch_ids"`
	CreatedAt    int64    `json:"created_at" gorm:"type:bigint;not null;default:0"`
	StartedAt    int64    `json:"started_at" gorm:"type:bigint;not null;default:0;index:idx_fp_runs_model_started,priority:2"`
	FinishedAt   int64    `json:"finished_at" gorm:"type:bigint;not null;default:0;index:idx_fp_runs_finished"`
	Status       string   `json:"status" gorm:"type:varchar(16);not null;default:'';index:idx_fp_runs_kind_status,priority:2"`
	Result       string   `json:"result" gorm:"type:varchar(16);not null;default:''"`
	PAudit       float64  `json:"p_audit" gorm:"column:p_audit;not null;default:0"`
	LayerResults LongText `json:"layer_results"`
	PurityFlags  string   `json:"purity_flags" gorm:"type:text"`
	Attribution  string   `json:"attribution" gorm:"type:text"`
	MixEstimate  string   `json:"mix_estimate" gorm:"type:text"`
	TokensUsed   int64    `json:"tokens_used" gorm:"type:bigint;not null;default:0"`
	CostEstimate float64  `json:"cost_estimate" gorm:"not null;default:0"`
	// Progress is the JSON progress of a running run (completed steps).
	// While a registration runs, CostEstimate is its spending ceiling: at
	// least what it may have spent, written before the requests are sent.
	Progress string `json:"progress" gorm:"type:text"`
	Error    string `json:"error" gorm:"type:text"`
	LogIndex int64  `json:"log_index" gorm:"type:bigint;not null;default:-1"`
	// NetworkPolicy of an end-to-end run: public, private_resolution or lab.
	// A lab run never reaches public state. Registration runs keep ''.
	NetworkPolicy string `json:"network_policy" gorm:"type:varchar(24);not null;default:''"`
	// ScheduledAt is the planned start of a pending run; WindowEnd the end of
	// its send window.
	ScheduledAt int64  `json:"scheduled_at" gorm:"type:bigint;not null;default:0"`
	WindowEnd   int64  `json:"window_end" gorm:"type:bigint;not null;default:0"`
	Seed        string `json:"seed" gorm:"type:varchar(16);not null;default:''"`
	PlanHash    string `json:"plan_hash" gorm:"type:varchar(64);not null;default:''"`
	// TriggerKind is never named "trigger", a reserved word in MySQL.
	TriggerKind string `json:"trigger_kind" gorm:"type:varchar(32);not null;default:''"`
	TriggerRef  string `json:"trigger_ref" gorm:"type:varchar(64);not null;default:''"`
	// ConfirmOf is the first REJECT run of the review a confirm run addresses.
	ConfirmOf      int64   `json:"confirm_of" gorm:"type:bigint;not null;default:0"`
	AuditTargetId  int64   `json:"audit_target_id" gorm:"type:bigint;not null;default:0"`
	ValidLayers    int     `json:"valid_layers" gorm:"not null;default:0"`
	DecisionReason string  `json:"decision_reason" gorm:"type:varchar(32);not null;default:''"`
	BhState        string  `json:"bh_state" gorm:"column:bh_state;type:varchar(24);not null;default:''"`
	EValue         float64 `json:"e_value" gorm:"column:e_value;not null;default:0"`
	MonitoredAt    int64   `json:"monitored_at" gorm:"type:bigint;not null;default:0"`
	// ProbesSent counts the probe requests written; a run that sent none is
	// never logged.
	ProbesSent int `json:"probes_sent" gorm:"not null;default:0"`
	// BudgetDay is the start of the budget day the run is charged to.
	BudgetDay         int64   `json:"budget_day" gorm:"type:bigint;not null;default:0"`
	BudgetLine        string  `json:"budget_line" gorm:"type:varchar(16);not null;default:''"`
	ReservedTokens    int64   `json:"reserved_tokens" gorm:"type:bigint;not null;default:0"`
	RefReservedTokens int64   `json:"ref_reserved_tokens" gorm:"type:bigint;not null;default:0"`
	ReservedUsd       float64 `json:"reserved_usd" gorm:"column:reserved_usd;not null;default:0"`
	RefReservedUsd    float64 `json:"ref_reserved_usd" gorm:"column:ref_reserved_usd;not null;default:0"`
	RefTokensUsed     int64   `json:"ref_tokens_used" gorm:"type:bigint;not null;default:0"`
	RefCostUsd        float64 `json:"ref_cost_usd" gorm:"column:ref_cost_usd;not null;default:0"`
	SettledAt         int64   `json:"settled_at" gorm:"type:bigint;not null;default:0"`
	// HeartbeatAt is the last tick that worked on the run; the orphan sweep
	// reads it, never the progress JSON.
	HeartbeatAt int64 `json:"heartbeat_at" gorm:"type:bigint;not null;default:0"`
}

func (FpRun) TableName() string { return "fp_runs" }

func (r *FpRun) BeforeSave(*gorm.DB) error {
	return requireFiniteFpColumns("fp_runs",
		fpFloatColumn{"p_audit", r.PAudit},
		fpFloatColumn{"cost_estimate", r.CostEstimate},
		fpFloatColumn{"e_value", r.EValue},
		fpFloatColumn{"reserved_usd", r.ReservedUsd},
		fpFloatColumn{"ref_reserved_usd", r.RefReservedUsd},
		fpFloatColumn{"ref_cost_usd", r.RefCostUsd})
}

// FpProbeResult is the outcome of one probe answer. Token counts are
// FpTokensMissing when the upstream did not report them; Match is
// FpMatchNotApplicable outside the KBF layer.
type FpProbeResult struct {
	Id     int64  `json:"id" gorm:"primaryKey;autoIncrement"`
	RunId  int64  `json:"run_id" gorm:"type:bigint;not null;default:0;index:idx_fp_probe_results_run,priority:1"`
	Layer  string `json:"layer" gorm:"type:varchar(16);not null;default:'';index:idx_fp_probe_results_run,priority:2"`
	Source string `json:"source" gorm:"type:varchar(32);not null;default:'';index:idx_fp_probe_results_run,priority:3"`
	// ProbeId is the KBF item id, FC question id or L1 string id.
	ProbeId    string `json:"probe_id" gorm:"type:varchar(64);not null;default:''"`
	Round      int    `json:"round" gorm:"not null;default:0"`
	SampleIdx  int    `json:"sample_idx" gorm:"column:sample_idx;not null;default:0"`
	RequestIdx int    `json:"request_idx" gorm:"column:request_idx;not null;default:0"`
	AnswerNorm string `json:"answer_norm" gorm:"type:varchar(32);not null;default:''"`
	Valid      bool   `json:"valid" gorm:"not null"`
	// Match is stored as match_flag: MATCH is a reserved word in MySQL.
	Match           int8    `json:"match" gorm:"column:match_flag;not null;default:0"`
	Category        string  `json:"category" gorm:"type:varchar(32);not null;default:''"`
	RankU           float64 `json:"rank_u" gorm:"column:rank_u;not null;default:0"`
	InputTokens     int     `json:"input_tokens" gorm:"not null;default:0"`
	OutputTokens    int     `json:"output_tokens" gorm:"not null;default:0"`
	CachedTokens    int     `json:"cached_tokens" gorm:"not null;default:0"`
	ReasoningTokens int     `json:"reasoning_tokens" gorm:"not null;default:0"`
	TtftMs          int     `json:"ttft_ms" gorm:"column:ttft_ms;not null;default:0"`
	LatencyMs       int     `json:"latency_ms" gorm:"column:latency_ms;not null;default:0"`
	Envelope        string  `json:"envelope" gorm:"type:varchar(255);not null;default:''"`
	SignatureCheck  string  `json:"signature_check" gorm:"type:varchar(32);not null;default:''"`
	CreatedAt       int64   `json:"created_at" gorm:"type:bigint;not null;default:0"`
}

func (FpProbeResult) TableName() string { return "fp_probe_results" }

// BeforeSave cuts the columns derived from upstream answers to their sizes:
// MySQL and PostgreSQL reject a longer value, which SQLite would store, so
// one oversized answer would otherwise fail a whole insert batch on some
// databases only.
func (r *FpProbeResult) BeforeSave(*gorm.DB) error {
	r.AnswerNorm = truncateFpColumn(r.AnswerNorm, 32)
	r.Category = truncateFpColumn(r.Category, 32)
	r.Envelope = truncateFpColumn(r.Envelope, 255)
	r.SignatureCheck = truncateFpColumn(r.SignatureCheck, 32)
	return requireFiniteFpColumns("fp_probe_results", fpFloatColumn{"rank_u", r.RankU})
}

// FpPassiveStat aggregates sampled real traffic per hour, node, channel and
// model.
type FpPassiveStat struct {
	Id                int64  `json:"id" gorm:"primaryKey;autoIncrement"`
	BucketHour        int64  `json:"bucket_hour" gorm:"type:bigint;not null;default:0;uniqueIndex:idx_fp_passive_stats_key,priority:1"`
	NodeId            string `json:"node_id" gorm:"type:varchar(128);not null;default:'';uniqueIndex:idx_fp_passive_stats_key,priority:2"`
	ChannelId         int    `json:"-" gorm:"not null;default:0;uniqueIndex:idx_fp_passive_stats_key,priority:3"`
	ModelKey          string `json:"model_key" gorm:"type:varchar(128);not null;default:'';uniqueIndex:idx_fp_passive_stats_key,priority:4"`
	N                 int64  `json:"n" gorm:"column:n;type:bigint;not null;default:0"`
	NUsageMissing     int64  `json:"n_usage_missing" gorm:"column:n_usage_missing;type:bigint;not null;default:0"`
	NTokenChecked     int64  `json:"n_token_checked" gorm:"column:n_token_checked;type:bigint;not null;default:0"`
	NTokenMismatch    int64  `json:"n_token_mismatch" gorm:"column:n_token_mismatch;type:bigint;not null;default:0"`
	NCachedNonzero    int64  `json:"n_cached_nonzero" gorm:"column:n_cached_nonzero;type:bigint;not null;default:0"`
	NReasoningNonzero int64  `json:"n_reasoning_nonzero" gorm:"column:n_reasoning_nonzero;type:bigint;not null;default:0"`
	TtftHist          string `json:"ttft_hist" gorm:"type:text"`
	TpsHist           string `json:"tps_hist" gorm:"type:text"`
	FinishReasons     string `json:"finish_reasons" gorm:"type:text"`
	EnvelopeClasses   string `json:"envelope_classes" gorm:"type:text"`
	UpdatedAt         int64  `json:"updated_at" gorm:"type:bigint;not null;default:0"`
	// NStream counts streams; NUsageEstimated the usage state "estimated";
	// NCacheEligible and NReasoningEligible the observations a cache or
	// reasoning count is expected from.
	NStream            int64 `json:"n_stream" gorm:"column:n_stream;type:bigint;not null;default:0"`
	NUsageEstimated    int64 `json:"n_usage_estimated" gorm:"column:n_usage_estimated;type:bigint;not null;default:0"`
	NCacheEligible     int64 `json:"n_cache_eligible" gorm:"column:n_cache_eligible;type:bigint;not null;default:0"`
	NReasoningEligible int64 `json:"n_reasoning_eligible" gorm:"column:n_reasoning_eligible;type:bigint;not null;default:0"`
	// The histograms are versioned JSON ({"v1":{"c":[...],"n":N,"s":S,"q":Q}});
	// the other columns are JSON count maps.
	LatencyHist      string `json:"latency_hist" gorm:"type:text"`
	TpsNsHist        string `json:"tps_ns_hist" gorm:"type:text"`
	TokenDeltaHist   string `json:"token_delta_hist" gorm:"type:text"`
	TokenSkipReasons string `json:"token_skip_reasons" gorm:"type:text"`
	UsageStates      string `json:"usage_states" gorm:"type:text"`
	RequestIdClasses string `json:"request_id_classes" gorm:"type:text"`
}

func (FpPassiveStat) TableName() string { return "fp_passive_stats" }

// FpModelStatus is the public state of one model on one audit path.
type FpModelStatus struct {
	Id              int64   `json:"id" gorm:"primaryKey;autoIncrement"`
	ModelKey        string  `json:"model_key" gorm:"type:varchar(128);not null;uniqueIndex:idx_fp_model_status_model_path,priority:1"`
	Path            string  `json:"path" gorm:"type:varchar(16);not null;uniqueIndex:idx_fp_model_status_model_path,priority:2"`
	State           string  `json:"state" gorm:"type:varchar(32);not null;default:''"`
	Since           int64   `json:"since" gorm:"type:bigint;not null;default:0"`
	LastRunAt       int64   `json:"last_run_at" gorm:"type:bigint;not null;default:0"`
	Runs7d          int     `json:"runs_7d" gorm:"column:runs_7d;not null;default:0"`
	Pass7d          int     `json:"pass_7d" gorm:"column:pass_7d;not null;default:0"`
	WilsonLo        float64 `json:"wilson_lo" gorm:"column:wilson_lo;not null;default:0"`
	WilsonHi        float64 `json:"wilson_hi" gorm:"column:wilson_hi;not null;default:0"`
	EValue          float64 `json:"e_value" gorm:"column:e_value;not null;default:0"`
	PurityFlags     string  `json:"purity_flags" gorm:"type:text"`
	MixEstimate     string  `json:"mix_estimate" gorm:"type:text"`
	Attribution     string  `json:"attribution" gorm:"type:text"`
	Layers          string  `json:"layers" gorm:"type:text"`
	BaselineSource  string  `json:"baseline_source" gorm:"type:varchar(16);not null;default:''"`
	BaselineAgeDays float64 `json:"baseline_age_days" gorm:"not null;default:0"`
	UpdatedAt       int64   `json:"updated_at" gorm:"type:bigint;not null;default:0"`
	// Reason explains State, e.g. baseline_stale.
	Reason        string `json:"reason" gorm:"type:varchar(64);not null;default:''"`
	BaselineId    int64  `json:"baseline_id" gorm:"type:bigint;not null;default:0"`
	AuditTargetId int64  `json:"audit_target_id" gorm:"type:bigint;not null;default:0"`
	MethodVersion string `json:"method_version" gorm:"type:varchar(32);not null;default:''"`
	// ReviewSince is the start of the open review (0 = none).
	ReviewSince int64 `json:"review_since" gorm:"type:bigint;not null;default:0"`
	// EAlarmRunId is the confirm run an e-value alarm scheduled.
	EAlarmRunId int64 `json:"e_alarm_run_id" gorm:"column:e_alarm_run_id;type:bigint;not null;default:0"`
	// L1FlagAt is the cooldown start of the confirm a flag-only L1 or L0
	// outcome triggered.
	L1FlagAt        int64 `json:"l1_flag_at" gorm:"column:l1_flag_at;type:bigint;not null;default:0"`
	ConfirmAttempts int   `json:"confirm_attempts" gorm:"not null;default:0"`
	// StateLogIndex is the last state_change entry (-1 = none).
	StateLogIndex int64 `json:"state_log_index" gorm:"type:bigint;not null;default:-1"`
	// Notes is admin JSON; it never holds channel ids.
	Notes string `json:"notes" gorm:"type:text"`
}

func (FpModelStatus) TableName() string { return "fp_model_status" }

func (s *FpModelStatus) BeforeSave(*gorm.DB) error {
	return requireFiniteFpColumns("fp_model_status",
		fpFloatColumn{"wilson_lo", s.WilsonLo},
		fpFloatColumn{"wilson_hi", s.WilsonHi},
		fpFloatColumn{"e_value", s.EValue},
		fpFloatColumn{"baseline_age_days", s.BaselineAgeDays})
}

// FpIncident is an incident opened by failed audits or monitor alarms.
type FpIncident struct {
	Id            int64    `json:"id" gorm:"primaryKey;autoIncrement"`
	ModelKey      string   `json:"model_key" gorm:"type:varchar(128);not null;default:'';index:idx_fp_incidents_model"`
	OpenedAt      int64    `json:"opened_at" gorm:"type:bigint;not null;default:0"`
	TriggerRunIds string   `json:"trigger_run_ids" gorm:"type:text"`
	Actions       LongText `json:"actions"`
	ResolvedAt    int64    `json:"resolved_at" gorm:"type:bigint;not null;default:0"`
	LogIndexes    string   `json:"log_indexes" gorm:"type:text"`
	// RecoveredAt is when the model left the inconsistent state (0 = not yet).
	RecoveredAt int64 `json:"recovered_at" gorm:"type:bigint;not null;default:0"`
}

func (FpIncident) TableName() string { return "fp_incidents" }

// FpEvalResult is one scenario of an accuracy evaluation (honest control,
// substitution, mixing) with its full false-positive distribution.
type FpEvalResult struct {
	Id            int64    `json:"id" gorm:"primaryKey;autoIncrement"`
	MethodVersion string   `json:"method_version" gorm:"type:varchar(32);not null;default:''"`
	BaselineId    int64    `json:"baseline_id" gorm:"type:bigint;not null;default:0;index:idx_fp_eval_results_baseline"`
	Scenario      string   `json:"scenario" gorm:"type:varchar(64);not null;default:''"`
	N             int      `json:"n" gorm:"column:n;not null;default:0"`
	Detections    int      `json:"detections" gorm:"not null;default:0"`
	CiLo          float64  `json:"ci_lo" gorm:"column:ci_lo;not null;default:0"`
	CiHi          float64  `json:"ci_hi" gorm:"column:ci_hi;not null;default:0"`
	FprValues     LongText `json:"fpr_values" gorm:"column:fpr_values"`
	Detail        string   `json:"detail" gorm:"type:text"`
	CreatedAt     int64    `json:"created_at" gorm:"type:bigint;not null;default:0"`
	LogIndex      int64    `json:"log_index" gorm:"type:bigint;not null;default:-1"`
}

func (FpEvalResult) TableName() string { return "fp_eval_results" }

func (e *FpEvalResult) BeforeSave(*gorm.DB) error {
	return requireFiniteFpColumns("fp_eval_results",
		fpFloatColumn{"ci_lo", e.CiLo},
		fpFloatColumn{"ci_hi", e.CiHi})
}

// FpSentinel is a disguised control target whose true configuration stays
// sealed in ConfigEnc until RevealAt.
type FpSentinel struct {
	Id        int64  `json:"id" gorm:"primaryKey;autoIncrement"`
	Alias     string `json:"alias" gorm:"type:varchar(128);not null;uniqueIndex:idx_fp_sentinels_alias"`
	Kind      string `json:"kind" gorm:"type:varchar(16);not null;default:''"`
	ConfigEnc string `json:"-" gorm:"column:config_enc;type:text"`
	RevealAt  int64  `json:"reveal_at" gorm:"type:bigint;not null;default:0"`
	CreatedAt int64  `json:"created_at" gorm:"type:bigint;not null;default:0"`
}

func (FpSentinel) TableName() string { return "fp_sentinels" }

// FpLogEntry is one entry of the transparency log. ModelKey and Subject are
// admin lookup keys, not part of the entry: Subject names what the entry is
// about (batch:<id>, run:<id>, baseline:<id>, method:<version>,
// incident:<id>, state:<path>, checkpoint:<size>, entry:<index>,
// keys:<change>, bundle:<sha256>); the model of a state_change is in
// ModelKey. ModelKeyHash is fpKeyHash(ModelKey), set on save, and carries
// the model index, so a model lookup is exact on every database.
type FpLogEntry struct {
	Id            int64    `json:"id" gorm:"primaryKey;autoIncrement"`
	LogIndex      int64    `json:"log_index" gorm:"type:bigint;not null;uniqueIndex:idx_fp_log_entries_log_index;index:idx_fp_log_entries_type,priority:2;index:idx_fp_log_entries_model,priority:2"`
	Type          string   `json:"type" gorm:"type:varchar(32);not null;default:'';index:idx_fp_log_entries_type,priority:1"`
	CanonicalJSON LongText `json:"canonical_json" gorm:"column:canonical_json"`
	LeafHash      string   `json:"leaf_hash" gorm:"type:varchar(64);not null;default:''"`
	CreatedAt     int64    `json:"created_at" gorm:"type:bigint;not null;default:0"`
	ModelKey      string   `json:"model_key" gorm:"type:varchar(128);not null;default:''"`
	Subject       string   `json:"subject" gorm:"type:varchar(128);not null;default:'';index:idx_fp_log_entries_subject"`
	ModelKeyHash  string   `json:"-" gorm:"type:varchar(64);not null;default:'';index:idx_fp_log_entries_model,priority:1"`
}

func (FpLogEntry) TableName() string { return "fp_log_entries" }

func (e *FpLogEntry) BeforeSave(*gorm.DB) error {
	e.ModelKeyHash = fpKeyHash(e.ModelKey)
	return nil
}

// FpLogHash stores one hash of the transparency log's Merkle tree, keyed by
// its tlog storage index.
type FpLogHash struct {
	StorageIndex int64  `json:"storage_index" gorm:"primaryKey;autoIncrement:false"`
	Hash         string `json:"hash" gorm:"type:varchar(64);not null;default:''"`
}

func (FpLogHash) TableName() string { return "fp_log_hashes" }

// FpCheckpoint is a signed checkpoint of the transparency log.
type FpCheckpoint struct {
	Id         int64  `json:"id" gorm:"primaryKey;autoIncrement"`
	TreeSize   int64  `json:"tree_size" gorm:"type:bigint;not null;uniqueIndex:idx_fp_checkpoints_tree_size"`
	RootHash   string `json:"root_hash" gorm:"type:varchar(64);not null;default:''"`
	SignedNote string `json:"signed_note" gorm:"type:text"`
	CreatedAt  int64  `json:"created_at" gorm:"type:bigint;not null;default:0"`
}

func (FpCheckpoint) TableName() string { return "fp_checkpoints" }

// FpAnchor is an external anchoring receipt of a checkpoint: one row per
// checkpoint, kind and target (the Rekor base URL or the calendar URL), so a
// submission is idempotent. RequestBody (Rekor only) is the signed request,
// persisted before the first submission. AlertedAt is when the row's one
// "not confirmed in time" notice went out, row state rather than notice
// dedupe.
type FpAnchor struct {
	Id             int64    `json:"id" gorm:"primaryKey;autoIncrement"`
	CheckpointSize int64    `json:"checkpoint_size" gorm:"type:bigint;not null;default:0;index:idx_fp_anchors_checkpoint;uniqueIndex:idx_fp_anchors_target,priority:1"`
	Kind           string   `json:"kind" gorm:"type:varchar(16);not null;default:'';uniqueIndex:idx_fp_anchors_target,priority:2"`
	Receipt        LongText `json:"receipt"`
	Status         string   `json:"status" gorm:"type:varchar(16);not null;default:'';index:idx_fp_anchors_due,priority:1"`
	ConfirmedAt    int64    `json:"confirmed_at" gorm:"type:bigint;not null;default:0"`
	CreatedAt      int64    `json:"created_at" gorm:"type:bigint;not null;default:0"`
	Target         string   `json:"target" gorm:"type:varchar(191);not null;default:'';uniqueIndex:idx_fp_anchors_target,priority:3"`
	// Digest is the hex SHA-256 of the anchored bytes.
	Digest      string   `json:"digest" gorm:"type:varchar(64);not null;default:''"`
	RequestBody LongText `json:"-" gorm:"column:request_body"`
	// ExternalID is the Rekor uuid; ExternalIndex the Rekor log index (-1 = none).
	ExternalID    string `json:"external_id" gorm:"column:external_id;type:varchar(128);not null;default:''"`
	ExternalIndex int64  `json:"external_index" gorm:"type:bigint;not null;default:-1"`
	Attempts      int    `json:"attempts" gorm:"not null;default:0"`
	NextAttemptAt int64  `json:"next_attempt_at" gorm:"type:bigint;not null;default:0;index:idx_fp_anchors_due,priority:2"`
	LastError     string `json:"-" gorm:"type:varchar(255);not null;default:''"`
	AlertedAt     int64  `json:"alerted_at" gorm:"type:bigint;not null;default:0"`
	UpdatedAt     int64  `json:"updated_at" gorm:"type:bigint;not null;default:0"`
}

func (FpAnchor) TableName() string { return "fp_anchors" }

// FpRunner is an audit runner identified by its Ed25519 public key.
type FpRunner struct {
	Id        int64  `json:"id" gorm:"primaryKey;autoIncrement"`
	RunnerId  string `json:"runner_id" gorm:"type:varchar(64);not null;uniqueIndex:idx_fp_runners_runner_id"`
	Name      string `json:"name" gorm:"type:varchar(128);not null;default:''"`
	Owner     string `json:"owner" gorm:"type:varchar(16);not null;default:''"`
	PublicKey string `json:"public_key" gorm:"type:varchar(128);not null;default:''"`
	Status    string `json:"status" gorm:"type:varchar(16);not null;default:''"`
	CreatedAt int64  `json:"created_at" gorm:"type:bigint;not null;default:0"`
}

func (FpRunner) TableName() string { return "fp_runners" }

// FpAuditAccount is an ordinary user and token that the end-to-end audits
// send through the public API. The user and token rows are created like any
// others; this row is the only place that marks them, and relay code never
// reads it.
type FpAuditAccount struct {
	Id           int64  `json:"id" gorm:"primaryKey;autoIncrement"`
	UserId       int    `json:"user_id" gorm:"not null;default:0;index:idx_fp_audit_accounts_user"`
	TokenId      int    `json:"token_id" gorm:"not null;default:0"`
	AccountGroup string `json:"account_group" gorm:"column:account_group;type:varchar(64);not null;default:''"`
	TokenGroup   string `json:"token_group" gorm:"column:token_group;type:varchar(64);not null;default:''"`
	// ActiveGroup is fpKeyHash(AccountGroup) while active and NULL once
	// retired. NULLs never collide in a unique index on SQLite, MySQL or
	// PostgreSQL, so it allows one active account per group; the hash keeps
	// groups that differ only in case, accents or trailing spaces apart on
	// MySQL too, as they are apart in the gateway.
	ActiveGroup *string `json:"-" gorm:"column:active_group;type:varchar(64);uniqueIndex:idx_fp_audit_accounts_active_group"`
	// TokenKeyEnc is the sealed token key; "" once retired.
	TokenKeyEnc string `json:"-" gorm:"column:token_key_enc;type:text"`
	Status      string `json:"status" gorm:"type:varchar(16);not null;default:''"`
	CreatedAt   int64  `json:"created_at" gorm:"type:bigint;not null;default:0"`
	RetiredAt   int64  `json:"retired_at" gorm:"type:bigint;not null;default:0"`
	ReplacedBy  int64  `json:"replaced_by" gorm:"type:bigint;not null;default:0"`
	LastCheckAt int64  `json:"last_check_at" gorm:"type:bigint;not null;default:0"`
	// LastCheckStatus is "ok", a failure class or a stop reason.
	LastCheckStatus string `json:"last_check_status" gorm:"type:varchar(32);not null;default:''"`
	// UserAuthVersion is users.auth_version after provisioning; a later
	// password reset changes the user's value, which a comparison detects.
	UserAuthVersion int64 `json:"-" gorm:"column:user_auth_version;type:bigint;not null;default:0"`
}

func (FpAuditAccount) TableName() string { return "fp_audit_accounts" }

// FpPassiveAlarm is one episode of a passive detector firing for a model,
// channel and detector. While the detector keeps firing and the row has not
// expired, the row is refreshed instead of a new one being inserted. Channel
// ids are never public. ModelKeyHash is fpKeyHash(ModelKey), set on save;
// the lookups by model use it, so they are exact on every database.
type FpPassiveAlarm struct {
	Id           int64  `json:"id" gorm:"primaryKey;autoIncrement"`
	ModelKey     string `json:"model_key" gorm:"type:varchar(128);not null;default:''"`
	ModelKeyHash string `json:"-" gorm:"type:varchar(64);not null;default:'';index:idx_fp_passive_alarms_open,priority:1"`
	ChannelId    int    `json:"-" gorm:"not null;default:0;index:idx_fp_passive_alarms_open,priority:2"`
	Detector     string `json:"detector" gorm:"type:varchar(32);not null;default:'';index:idx_fp_passive_alarms_open,priority:3"`
	ExpiresAt    int64  `json:"expires_at" gorm:"type:bigint;not null;default:0;index:idx_fp_passive_alarms_open,priority:4"`
	// Flag is the purity flag the episode raises ('' = none); Action is how
	// the alarm was handled ('' = not yet).
	Flag          string  `json:"flag" gorm:"type:varchar(32);not null;default:''"`
	Action        string  `json:"action" gorm:"type:varchar(24);not null;default:''"`
	ConfirmRunId  int64   `json:"confirm_run_id" gorm:"not null;default:0"`
	MethodVersion string  `json:"method_version" gorm:"type:varchar(32);not null;default:''"`
	WindowStart   int64   `json:"window_start" gorm:"type:bigint;not null;default:0"`
	WindowEnd     int64   `json:"window_end" gorm:"type:bigint;not null;default:0"`
	PValue        float64 `json:"p_value" gorm:"not null;default:0"`
	// Statistic is the JSON of the detector's statistic.
	Statistic  string `json:"statistic" gorm:"type:text"`
	CreatedAt  int64  `json:"created_at" gorm:"type:bigint;not null;default:0;index:idx_fp_passive_alarms_created"`
	LastSeenAt int64  `json:"last_seen_at" gorm:"type:bigint;not null;default:0"`
}

func (FpPassiveAlarm) TableName() string { return "fp_passive_alarms" }

func (a *FpPassiveAlarm) BeforeSave(*gorm.DB) error {
	a.ModelKeyHash = fpKeyHash(a.ModelKey)
	return requireFiniteFpColumns("fp_passive_alarms", fpFloatColumn{"p_value", a.PValue})
}

// FpTokenFraming is a measured per-message token framing of a reference: the
// tokens a chat request adds around its messages. At most one row per
// reference is active.
type FpTokenFraming struct {
	Id          int64  `json:"id" gorm:"primaryKey;autoIncrement"`
	ReferenceId int64  `json:"reference_id" gorm:"not null;default:0;index:idx_fp_token_framings_ref,priority:1"`
	ModelKey    string `json:"model_key" gorm:"type:varchar(128);not null;default:'';index:idx_fp_token_framings_model,priority:1"`
	SourceType  string `json:"source_type" gorm:"type:varchar(16);not null;default:''"`
	Method      string `json:"method" gorm:"type:varchar(24);not null;default:''"`
	Status      string `json:"status" gorm:"type:varchar(16);not null;default:'';index:idx_fp_token_framings_model,priority:2"`
	RunId       int64  `json:"run_id" gorm:"not null;default:0"`
	// Data is the JSON framing.
	Data       string `json:"data" gorm:"type:text"`
	CapturedAt int64  `json:"captured_at" gorm:"type:bigint;not null;default:0;index:idx_fp_token_framings_ref,priority:2"`
	CreatedAt  int64  `json:"created_at" gorm:"type:bigint;not null;default:0"`
}

func (FpTokenFraming) TableName() string { return "fp_token_framings" }

// FpAuditTarget is one model the end-to-end audits cover. The relay never
// reads it. Group names are admin data and never reach a public response.
type FpAuditTarget struct {
	Id       int64  `json:"id" gorm:"primaryKey;autoIncrement"`
	ModelKey string `json:"model_key" gorm:"type:varchar(128);not null;uniqueIndex:idx_fp_audit_targets_model"`
	// PublicName is the name sent to /v1/*. Never empty: the save path fills
	// it with ModelKey. Unique, because the passive index maps a public name
	// to one target.
	PublicName string `json:"public_name" gorm:"type:varchar(128);not null;default:'';uniqueIndex:idx_fp_audit_targets_public"`
	// ModelKeyFold and PublicNameFold are fpFoldedKeyHash of ModelKey and
	// PublicName, set on save. Their unique indexes refuse a second target
	// whose key or name differs only in case, accents, compatibility forms
	// or trailing spaces on every database: MySQL's default collations
	// compare such keys equal, so the two targets would share their rows in
	// the phase-1 tables keyed by model_key there.
	ModelKeyFold   string `json:"-" gorm:"type:varchar(64);not null;default:'';uniqueIndex:idx_fp_audit_targets_model_fold"`
	PublicNameFold string `json:"-" gorm:"type:varchar(64);not null;default:'';uniqueIndex:idx_fp_audit_targets_public_fold"`
	// Family is the vendor family ('' = the baseline vendor); AuditGroup the
	// audited user group ('' = "default"); AuditProtocol overrides the
	// baseline protocol ('' = no override); AuditsPerDay overrides the
	// setting audits_per_model_per_day (0 = the setting); AuditIntervalDays
	// overrides the setting audit_interval_days (0 = the setting).
	Family            string `json:"family" gorm:"type:varchar(64);not null;default:''"`
	AuditGroup        string `json:"audit_group" gorm:"type:varchar(64);not null;default:''"`
	AuditProtocol     string `json:"audit_protocol" gorm:"type:varchar(32);not null;default:''"`
	AuditsPerDay      int    `json:"audits_per_day" gorm:"not null;default:0"`
	AuditIntervalDays int    `json:"audit_interval_days" gorm:"not null;default:0"`
	// BaselineModelKey is the model key whose references, baseline, KBF/FC
	// batches and LINEUP pool audit this target ('' = ModelKey). Several
	// targets (site names of one real model) may share one. Admin data.
	BaselineModelKey string `json:"baseline_model_key" gorm:"type:varchar(128);not null;default:''"`
	// Relay marks a site name served through relays that add their own
	// prompts. Its state is computed as for any target, its runs form their
	// own daily BH family, and the user summary shows facts instead of its
	// state. The column is nullable so that AutoMigrate can add it to a
	// populated table on every database; a row older than the column holds
	// NULL, which scans as false into a new struct, and every save writes the
	// value. Never filter on relay = false in SQL.
	Relay bool `json:"relay"`
	// PendingEnable marks a site name saved before its baseline was ready:
	// it is kept disabled and the console offers to enable it once the
	// baseline and the audit checks pass. Cleared when the target is
	// enabled, or when root disables it explicitly. Nullable like Relay
	// (rows older than the column hold NULL, which scans as false); never
	// filter on pending_enable = false in SQL.
	PendingEnable bool `json:"pending_enable"`
	// QuickCheck includes the site name in the scheduled key-less quick
	// checks (fingerprint_setting.quick_check_enabled), the default audit
	// whose readings feed the user page. Nullable like Relay; rows older than
	// the column are switched on once at startup
	// (BackfillFpAuditTargetQuickCheckTx), a stored false is kept.
	QuickCheck bool `json:"quick_check"`
	// Enabled is "deep comparison on": the optional comparison audit against
	// a baseline (every e2e, passive, channel and maintenance path keys off
	// it). A target row itself is the name's membership in the audit.
	Enabled   bool  `json:"enabled" gorm:"not null"`
	CreatedAt int64 `json:"created_at" gorm:"type:bigint;not null;default:0"`
	UpdatedAt int64 `json:"updated_at" gorm:"type:bigint;not null;default:0"`
}

func (FpAuditTarget) TableName() string { return "fp_audit_targets" }

func (t *FpAuditTarget) BeforeSave(*gorm.DB) error {
	t.ModelKeyFold = fpFoldedKeyHash(t.ModelKey)
	t.PublicNameFold = fpFoldedKeyHash(t.PublicName)
	return nil
}

// BaselineKey is the model key whose baseline audits t.
func (t *FpAuditTarget) BaselineKey() string { return cmp.Or(t.BaselineModelKey, t.ModelKey) }

// FpRunRequest is one request (one call) of a run: its due time, state and
// charge. Planned rows (ParentSeq 0, Seq from 1) are the plan; a compound
// slot (a LINEUP turn, an L0 check) adds one child row per further call with
// ParentSeq = the planned row's Seq and Seq 1..n within it. It never holds
// probe or answer text. SiteRequestId is for a manual admin lookup only.
type FpRunRequest struct {
	Id        int64  `json:"id" gorm:"primaryKey;autoIncrement"`
	RunId     int64  `json:"run_id" gorm:"type:bigint;not null;default:0;uniqueIndex:idx_fp_run_requests_run_seq,priority:1;index:idx_fp_run_requests_due,priority:1"`
	ParentSeq int    `json:"parent_seq" gorm:"not null;default:0;uniqueIndex:idx_fp_run_requests_run_seq,priority:2"`
	Seq       int    `json:"seq" gorm:"not null;default:0;uniqueIndex:idx_fp_run_requests_run_seq,priority:3"`
	Layer     string `json:"layer" gorm:"type:varchar(16);not null;default:''"`
	SlotRole  string `json:"slot_role" gorm:"type:varchar(16);not null;default:''"`
	ProbeId   string `json:"probe_id" gorm:"type:varchar(64);not null;default:''"`
	// Round is the probe's round; a filler row (slot role filler, probe id
	// "<corpus_id>#<idx>") holds the max_tokens it is sent with instead.
	Round     int `json:"round" gorm:"not null;default:0"`
	SampleIdx int `json:"sample_idx" gorm:"not null;default:0"`
	// Conditional marks a spare that is sent only when needed.
	Conditional   bool    `json:"conditional" gorm:"not null"`
	Stream        bool    `json:"stream" gorm:"not null"`
	DueAt         int64   `json:"due_at" gorm:"type:bigint;not null;default:0;index:idx_fp_run_requests_due,priority:3"`
	Status        string  `json:"status" gorm:"type:varchar(16);not null;default:'';index:idx_fp_run_requests_due,priority:2"`
	Attempts      int     `json:"attempts" gorm:"not null;default:0"`
	SentAt        int64   `json:"sent_at" gorm:"type:bigint;not null;default:0"`
	DoneAt        int64   `json:"done_at" gorm:"type:bigint;not null;default:0"`
	FailureClass  string  `json:"failure_class" gorm:"type:varchar(32);not null;default:''"`
	HttpStatus    int     `json:"http_status" gorm:"not null;default:0"`
	SiteRequestId string  `json:"-" gorm:"type:varchar(64);not null;default:''"`
	UsageState    string  `json:"usage_state" gorm:"type:varchar(16);not null;default:''"`
	InputTokens   int64   `json:"input_tokens" gorm:"type:bigint;not null;default:0"`
	OutputTokens  int64   `json:"output_tokens" gorm:"type:bigint;not null;default:0"`
	CostUsd       float64 `json:"cost_usd" gorm:"column:cost_usd;not null;default:0"`
	Estimated     bool    `json:"estimated" gorm:"not null"`
	// ResultId is the fp_probe_results row of the answer (0 = none).
	ResultId  int64 `json:"result_id" gorm:"type:bigint;not null;default:0"`
	CreatedAt int64 `json:"created_at" gorm:"type:bigint;not null;default:0"`
}

func (FpRunRequest) TableName() string { return "fp_run_requests" }

func (r *FpRunRequest) BeforeSave(*gorm.DB) error {
	return requireFiniteFpColumns("fp_run_requests", fpFloatColumn{"cost_usd", r.CostUsd})
}

// FpBudgetDay is the spend ledger of one budget day and one pool. The day is
// the UTC day (decided).
type FpBudgetDay struct {
	Id                int64   `json:"id" gorm:"primaryKey;autoIncrement"`
	DayStart          int64   `json:"day_start" gorm:"type:bigint;not null;default:0;uniqueIndex:idx_fp_budget_days_key,priority:1"`
	Pool              string  `json:"pool" gorm:"type:varchar(16);not null;default:'';uniqueIndex:idx_fp_budget_days_key,priority:2"`
	ReservedTokens    int64   `json:"reserved_tokens" gorm:"type:bigint;not null;default:0"`
	ReservedUsd       float64 `json:"reserved_usd" gorm:"column:reserved_usd;not null;default:0"`
	SpentTokens       int64   `json:"spent_tokens" gorm:"type:bigint;not null;default:0"`
	SpentUsd          float64 `json:"spent_usd" gorm:"column:spent_usd;not null;default:0"`
	Requests          int64   `json:"requests" gorm:"type:bigint;not null;default:0"`
	EstimatedRequests int64   `json:"estimated_requests" gorm:"type:bigint;not null;default:0"`
	// LineTotals is the JSON {line: {tokens, usd, requests}}, written under
	// the row lock.
	LineTotals string `json:"line_totals" gorm:"type:text"`
	UpdatedAt  int64  `json:"updated_at" gorm:"type:bigint;not null;default:0"`
}

func (FpBudgetDay) TableName() string { return "fp_budget_days" }

func (d *FpBudgetDay) BeforeSave(*gorm.DB) error {
	return requireFiniteFpColumns("fp_budget_days",
		fpFloatColumn{"reserved_usd", d.ReservedUsd},
		fpFloatColumn{"spent_usd", d.SpentUsd})
}

// FpAdminNotice deduplicates root notices per kind and subject. It is the
// only notice dedupe of the feature: the log and account tables keep no
// alert state. LastDetail holds ids, counts and codes only.
type FpAdminNotice struct {
	Id         int64  `json:"id" gorm:"primaryKey;autoIncrement"`
	Kind       string `json:"kind" gorm:"type:varchar(32);not null;default:'';uniqueIndex:idx_fp_admin_notices_key,priority:1"`
	Subject    string `json:"subject" gorm:"type:varchar(160);not null;default:'';uniqueIndex:idx_fp_admin_notices_key,priority:2"`
	LastSentAt int64  `json:"last_sent_at" gorm:"type:bigint;not null;default:0"`
	SentCount  int64  `json:"sent_count" gorm:"type:bigint;not null;default:0"`
	LastDetail string `json:"last_detail" gorm:"type:text"`
}

func (FpAdminNotice) TableName() string { return "fp_admin_notices" }

type fpFloatColumn struct {
	name  string
	value float64
}

func requireFiniteFpColumns(table string, columns ...fpFloatColumn) error {
	for _, column := range columns {
		if math.IsNaN(column.value) || math.IsInf(column.value, 0) {
			return fmt.Errorf("%s.%s must be a finite number", table, column.name)
		}
	}
	return nil
}

// fpUpdateColumns guards a field map passed to Updates of row's table
// (&FpBaseline{}, &FpRun{}, ...): hooks do not see map values, and the id is
// never rewritten. Updates takes a struct field name (ModelKey) as well as
// a column (model_key), so the fields are returned in a new map keyed by
// column, where a check of a column sees its one spelling; an unknown key
// or a column given twice is refused. String values are cleaned
// (cleanFpText), since an error text can carry an upstream body.
func fpUpdateColumns(row any, fields map[string]any) (map[string]any, error) {
	stmt := &gorm.Statement{DB: DB}
	if err := stmt.Parse(row); err != nil {
		return nil, err
	}
	table := stmt.Schema.Table
	columns := make(map[string]any, len(fields)+3)
	for key, value := range fields {
		field := stmt.Schema.LookUpField(key)
		if field == nil || field.DBName == "" {
			return nil, fmt.Errorf("%s has no column %s", table, key)
		}
		column := field.DBName
		if _, twice := columns[column]; twice {
			return nil, fmt.Errorf("%s.%s is given twice", table, column)
		}
		if column == "id" {
			return nil, fmt.Errorf("%s.id cannot be updated", table)
		}
		switch typed := value.(type) {
		case float64:
			if math.IsNaN(typed) || math.IsInf(typed, 0) {
				return nil, fmt.Errorf("%s.%s must be a finite number", table, column)
			}
		case string:
			value = cleanFpText(typed)
		}
		columns[column] = value
	}
	return columns, nil
}

// cleanFpText removes NUL bytes and replaces invalid UTF-8, which MySQL
// (utf8mb4) and PostgreSQL refuse to store and SQLite would keep.
func cleanFpText(value string) string {
	return strings.ToValidUTF8(strings.ReplaceAll(value, "\x00", ""), "\uFFFD")
}

func truncateFpColumn(value string, size int) string {
	value = cleanFpText(value)
	if utf8.RuneCountInString(value) <= size {
		return value
	}
	return string([]rune(value)[:size])
}

// fpKeyHash returns the hex SHA-256 of a case-sensitive key such as a model
// key or a group, or "" for "". A lookup on the hash is exact on every
// database; on the key itself, MySQL's default collations would also match
// keys that differ only in case, accents or trailing spaces.
func fpKeyHash(key string) string {
	if key == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// fpFoldedKeyHash is fpKeyHash of key folded about as MySQL's default
// collations compare it: compatibility forms (full-width letters,
// ligatures) decomposed, accents and format characters such as zero-width
// spaces removed, the case folded and trailing spaces cut.
func fpFoldedKeyHash(key string) string {
	// A transform chain keeps state, so each call builds its own.
	folder := transform.Chain(norm.NFKD, runes.Remove(runes.Predicate(func(r rune) bool {
		return unicode.In(r, unicode.Mn, unicode.Cf)
	})), cases.Fold(), norm.NFC)
	folded, _, err := transform.String(folder, key)
	if err != nil {
		folded = strings.ToLower(key)
	}
	return fpKeyHash(strings.TrimRight(folded, " "))
}

// The model_key columns of the phase-1 tables carry no hash, and a SQL
// condition on them compares under the database collation: MySQL's default
// collations also match keys that differ only in case, accents or trailing
// spaces. So the reads by model key in this package drop, in Go, the rows
// whose key is not exactly the one asked for, and are exact on every
// database. Two places keep the collated match: MergeFpPassiveStat, whose
// phase-1 unique key merges such keys on MySQL, and the status lock of
// CancelFpRun, which at worst also locks the other key's row.

// fpExactModelIDs returns the ids of the rows that query (on a table with
// id and model_key columns) selects whose model_key is exactly modelKey, in
// the query's order.
func fpExactModelIDs(query *gorm.DB, modelKey string) ([]int64, error) {
	var rows []struct {
		Id       int64
		ModelKey string
	}
	if err := query.Select("id", "model_key").Scan(&rows).Error; err != nil {
		return nil, err
	}
	ids := []int64{}
	for _, row := range rows {
		if row.ModelKey == modelKey {
			ids = append(ids, row.Id)
		}
	}
	return ids, nil
}

// fpFirstExactRunPage is how many id and model_key pairs fpFirstExactRun
// reads at a time after the first row.
const fpFirstExactRunPage = 256

// fpFirstExactRun returns the first fp_runs row, in the order of the query
// that newQuery builds (a fresh one per call, ordered down to a unique
// column), whose model_key is exactly modelKey, without layer_results, or
// (nil, nil). It reads the id and model_key of one row first, since a
// collated match of another key is rare, then of pages of rows, and loads
// the full row by id with tx.
func fpFirstExactRun(tx *gorm.DB, newQuery func() *gorm.DB, modelKey string) (*FpRun, error) {
	for offset, size := 0, 1; ; offset, size = offset+size, fpFirstExactRunPage {
		var rows []struct {
			Id       int64
			ModelKey string
		}
		if err := newQuery().Select("id", "model_key").Offset(offset).Limit(size).Scan(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			if row.ModelKey != modelKey {
				continue
			}
			var run FpRun
			if err := tx.Omit("layer_results").First(&run, "id = ?", row.Id).Error; err != nil {
				return nil, err
			}
			return &run, nil
		}
		if len(rows) < size {
			return nil, nil
		}
	}
}

// pageFpRows is paginateFp on rows already read: rows[start:start+num], or
// every row from start on when num <= 0.
func pageFpRows[T any](rows []T, start, num int) []T {
	rows = rows[min(max(start, 0), len(rows)):]
	if num > 0 {
		rows = rows[:min(num, len(rows))]
	}
	return rows
}

// ---------------------------------------------------------------------------
// References
// ---------------------------------------------------------------------------

// GetFpReference returns gorm.ErrRecordNotFound when id does not exist.
func GetFpReference(id int64) (*FpReference, error) {
	var ref FpReference
	if err := DB.First(&ref, "id = ?", id).Error; err != nil {
		return nil, err
	}
	return &ref, nil
}

// LockFpReferenceTx locks the reference row id until tx ends, or returns
// gorm.ErrRecordNotFound. It serializes the writers that must not create a
// second run of one kind for the same reference.
func LockFpReferenceTx(tx *gorm.DB, id int64) error {
	var ref FpReference
	return lockForUpdate(tx).Select("id").First(&ref, "id = ?", id).Error
}

// HasActiveFpRunOfReferenceTx reports, read with tx, whether a run of kind
// for reference referenceID is pending or running.
func HasActiveFpRunOfReferenceTx(tx *gorm.DB, kind string, referenceID int64) (bool, error) {
	var ids []int64
	err := tx.Model(&FpRun{}).Where("kind = ? AND reference_id = ? AND status IN ?", kind, referenceID, fpRunActiveStatuses).
		Limit(1).Pluck("id", &ids).Error
	return len(ids) > 0, err
}

// GetFpReferenceByModelSource returns (nil, nil) when the model, exactly
// modelKey, has no reference of that source type. The unique index allows
// one row per key under the collation, so one row is read.
func GetFpReferenceByModelSource(modelKey, sourceType string) (*FpReference, error) {
	var refs []FpReference
	if err := DB.Where("model_key = ? AND source_type = ?", modelKey, sourceType).Limit(1).Find(&refs).Error; err != nil {
		return nil, err
	}
	if len(refs) == 0 || refs[0].ModelKey != modelKey {
		return nil, nil
	}
	return &refs[0], nil
}

// GetFpReferencesByIDs returns the references among ids, ordered by id;
// missing ids are skipped.
func GetFpReferencesByIDs(ids []int64) ([]FpReference, error) {
	refs := []FpReference{}
	if len(ids) == 0 {
		return refs, nil
	}
	err := DB.Where("id IN ?", ids).Order("id").Find(&refs).Error
	return refs, err
}

// ListFpReferences returns every reference, ordered by id.
func ListFpReferences() ([]FpReference, error) {
	refs := []FpReference{}
	err := DB.Order("id").Find(&refs).Error
	return refs, err
}

// SaveFpReference inserts ref when its Id is 0, and otherwise rewrites every
// column of the existing row except id and created_at (zero values
// included). It sets the timestamps. Updating an id that does not exist
// returns gorm.ErrRecordNotFound. Inserting a second reference of the same
// model and source type fails on the unique index; the refusal is then a
// *common.Message with the key of ErrFpReferenceTaken naming the stored
// model key, which on MySQL may differ from ref's in case, accents or
// trailing spaces, so GetFpReferenceByModelSource does not find it first.
func SaveFpReference(ref *FpReference) error {
	now := common.GetTimestamp()
	ref.UpdatedAt = now
	if ref.Id == 0 {
		ref.CreatedAt = now
		err := DB.Create(ref).Error
		if err == nil {
			return nil
		}
		var taken []FpReference
		if findErr := DB.Where("model_key = ? AND source_type = ?", ref.ModelKey, ref.SourceType).
			Limit(1).Find(&taken).Error; findErr == nil && len(taken) > 0 {
			return common.NewMessage(ErrFpReferenceTaken.Key, map[string]any{"model": taken[0].ModelKey, "source": ref.SourceType})
		}
		return err
	}
	result := DB.Model(ref).Select("*").Omit("id", "created_at").Updates(ref)
	if result.Error != nil || result.RowsAffected > 0 {
		return result.Error
	}
	// MySQL counts only changed rows, so 0 can also mean "no change".
	var count int64
	if err := DB.Model(&FpReference{}).Where("id = ?", ref.Id).Count(&count).Error; err != nil {
		return err
	}
	if count == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

// DeleteFpReference deletes a reference unless a building or active
// baseline, or a pending or running run, refers to it. The refusal names
// the blocker: ErrFpReferenceBaselineInUse with the newest such baseline,
// or ErrFpReferenceRunActive with the oldest such run (callers compare the
// message key). A registration run refers to its target (reference_id) and
// to the discriminators listed in its progress, which its confirmed plan
// covers: deleting one would make the run impossible to resume. Deleting an
// id that does not exist is not an error. Ids kept in other references'
// DiscriminatorIds are not cleaned up: readers skip missing ids.
func DeleteFpReference(id int64) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		var baselines []int64
		if err := tx.Model(&FpBaseline{}).
			Where("reference_id = ? AND status IN ?", id, []string{FpBaselineStatusBuilding, FpBaselineStatusActive}).
			Order("id DESC").Limit(1).Pluck("id", &baselines).Error; err != nil {
			return err
		}
		if len(baselines) > 0 {
			return common.NewMessage(ErrFpReferenceBaselineInUse.Key, map[string]any{"id": id, "baseline": baselines[0]})
		}
		// Few runs are pending or running at a time; the discriminator ids
		// are inside the progress JSON, which no SQL filters portably.
		var runs []FpRun
		if err := tx.Select("id", "reference_id", "progress").
			Where("status IN ?", []string{FpRunStatusPending, FpRunStatusRunning}).
			Order("id").Find(&runs).Error; err != nil {
			return err
		}
		if i := slices.IndexFunc(runs, func(run FpRun) bool { return run.usesReference(id) }); i >= 0 {
			return common.NewMessage(ErrFpReferenceRunActive.Key, map[string]any{"id": id, "run": runs[i].Id})
		}
		return tx.Where("id = ?", id).Delete(&FpReference{}).Error
	})
}

// usesReference reports whether the run targets reference id or lists it
// among the discriminators of its progress. Unreadable progress counts as a
// use, so a run is never left without a reference it may need.
func (r *FpRun) usesReference(id int64) bool {
	if r.ReferenceId == id {
		return true
	}
	if strings.TrimSpace(r.Progress) == "" {
		return false
	}
	var progress struct {
		DiscriminatorIDs []int64 `json:"discriminator_ids"`
	}
	if err := common.UnmarshalJsonStr(r.Progress, &progress); err != nil {
		return true
	}
	return slices.Contains(progress.DiscriminatorIDs, id)
}

// ---------------------------------------------------------------------------
// Method versions
// ---------------------------------------------------------------------------

// GetActiveFpMethodVersion returns (nil, nil) when no version is active.
func GetActiveFpMethodVersion() (*FpMethodVersion, error) {
	return GetActiveFpMethodVersionTx(DB)
}

// GetFpMethodVersion returns the version named exactly version, or (nil,
// nil).
func GetFpMethodVersion(version string) (*FpMethodVersion, error) {
	return GetFpMethodVersionTx(DB, version)
}

// GetFpMethodVersionTx is GetFpMethodVersion read with tx (DB or a
// transaction). The unique index allows one row per name under the
// collation, which on MySQL also matches names that differ only in case,
// accents or trailing spaces, so one row is read and compared exactly.
func GetFpMethodVersionTx(tx *gorm.DB, version string) (*FpMethodVersion, error) {
	var versions []FpMethodVersion
	if err := tx.Where("version = ?", version).Limit(1).Find(&versions).Error; err != nil {
		return nil, err
	}
	if len(versions) == 0 || versions[0].Version != version {
		return nil, nil
	}
	return &versions[0], nil
}

// ListFpMethodVersions returns every version, newest first.
func ListFpMethodVersions() ([]FpMethodVersion, error) {
	versions := []FpMethodVersion{}
	err := DB.Order("id DESC").Find(&versions).Error
	return versions, err
}

// ActivateFpMethodVersion inserts v as the active version and marks the
// previously active one superseded, in one transaction. It sets Status,
// and ActivatedAt and CreatedAt when they are 0. v.Version must be new: a
// reused name fails on the unique index, which also stops two concurrent
// activations that computed the same next name.
func ActivateFpMethodVersion(v *FpMethodVersion) error {
	return ActivateFpMethodVersionTx(v, nil)
}

// ActivateFpMethodVersionTx is ActivateFpMethodVersion with a hook that runs
// inside the activation transaction after v is inserted: it appends the
// version's transparency log entry and returns its index, which is written
// to v.LogIndex in the same transaction. A hook error rolls the activation
// back.
func ActivateFpMethodVersionTx(v *FpMethodVersion, hook func(tx *gorm.DB) (int64, error)) error {
	if v.Version == "" {
		return errors.New("fp_method_versions.version is required")
	}
	now := common.GetTimestamp()
	if v.ActivatedAt == 0 {
		v.ActivatedAt = now
	}
	if v.CreatedAt == 0 {
		v.CreatedAt = now
	}
	v.Status = FpMethodStatusActive
	return DB.Transaction(func(tx *gorm.DB) error {
		var active []FpMethodVersion
		if err := lockForUpdate(tx).Where("status = ?", FpMethodStatusActive).Find(&active).Error; err != nil {
			return err
		}
		if len(active) > 0 {
			ids := make([]int64, len(active))
			for i, version := range active {
				ids[i] = version.Id
			}
			if err := tx.Model(&FpMethodVersion{}).Where("id IN ?", ids).
				Update("status", FpMethodStatusSuperseded).Error; err != nil {
				return err
			}
		}
		if err := tx.Create(v).Error; err != nil {
			return err
		}
		if hook == nil {
			return nil
		}
		index, err := hook(tx)
		if err != nil {
			return err
		}
		if err := tx.Model(&FpMethodVersion{}).Where("id = ?", v.Id).Update("log_index", index).Error; err != nil {
			return err
		}
		v.LogIndex = index
		return nil
	})
}

// ---------------------------------------------------------------------------
// Baselines
// ---------------------------------------------------------------------------

// CreateFpBaseline inserts b with tx (DB or a transaction), setting
// CreatedAt when it is 0.
func CreateFpBaseline(tx *gorm.DB, b *FpBaseline) error {
	if b.CreatedAt == 0 {
		b.CreatedAt = common.GetTimestamp()
	}
	return tx.Create(b).Error
}

// UpdateFpBaseline writes the given columns (zero values included).
func UpdateFpBaseline(id int64, fields map[string]any) error {
	return UpdateFpBaselineTx(DB, id, fields)
}

// UpdateFpBaselineTx is UpdateFpBaseline with tx (DB or a transaction).
func UpdateFpBaselineTx(tx *gorm.DB, id int64, fields map[string]any) error {
	if len(fields) == 0 {
		return nil
	}
	columns, err := fpUpdateColumns(&FpBaseline{}, fields)
	if err != nil {
		return err
	}
	return tx.Model(&FpBaseline{}).Where("id = ?", id).Updates(columns).Error
}

// FailBuildingFpBaseline marks the baseline failed when it is still being
// built; a baseline in any other status is left alone.
func FailBuildingFpBaseline(id int64) error {
	return DB.Model(&FpBaseline{}).Where("id = ? AND status = ?", id, FpBaselineStatusBuilding).
		Update("status", FpBaselineStatusFailed).Error
}

// GetFpBaseline returns gorm.ErrRecordNotFound when id does not exist.
func GetFpBaseline(id int64) (*FpBaseline, error) {
	return GetFpBaselineTx(DB, id)
}

// ListFpBaselines pages through the baselines of exactly modelKey (an empty
// key for every model), newest first, with the total count. Data and
// Calibration are not loaded; read one baseline with GetFpBaseline. num <= 0
// returns every row from start on.
func ListFpBaselines(modelKey string, start, num int) ([]FpBaseline, int64, error) {
	query := DB.Model(&FpBaseline{}).Omit("data", "calibration").Order("id DESC")
	if modelKey != "" {
		// Filtered and paged here, where the key compares exactly.
		baselines := []FpBaseline{}
		if err := query.Where("model_key = ?", modelKey).Find(&baselines).Error; err != nil {
			return nil, 0, err
		}
		baselines = slices.DeleteFunc(baselines, func(b FpBaseline) bool { return b.ModelKey != modelKey })
		return pageFpRows(baselines, start, num), int64(len(baselines)), nil
	}
	var total int64
	if err := DB.Model(&FpBaseline{}).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	baselines := []FpBaseline{}
	err := paginateFp(query, start, num).Find(&baselines).Error
	return baselines, total, err
}

// GetActiveFpBaseline returns the newest active baseline of exactly
// modelKey from sourceType (an empty sourceType for any source), or
// (nil, nil) when there is none.
func GetActiveFpBaseline(modelKey, sourceType string) (*FpBaseline, error) {
	query := DB.Model(&FpBaseline{}).Where("model_key = ? AND status = ?", modelKey, FpBaselineStatusActive)
	if sourceType != "" {
		query = query.Where("source_type = ?", sourceType)
	}
	ids, err := fpExactModelIDs(query.Order("id DESC"), modelKey)
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	return GetFpBaselineTx(DB, ids[0])
}

// SupersedeFpBaselines marks the active and stale baselines of the model and
// source type superseded, except exceptID. Reserved for phase 2 (stale
// baselines); registration supersedes through ActivateFpBaseline.
func SupersedeFpBaselines(modelKey, sourceType string, exceptID int64) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		return supersedeFpBaselines(tx, modelKey, sourceType, exceptID)
	})
}

// supersedeFpBaselines supersedes the baselines of exactly modelKey. They
// are found with a locking read, which waits for a concurrent activation as
// the update itself would.
func supersedeFpBaselines(tx *gorm.DB, modelKey, sourceType string, exceptID int64) error {
	superseded := []string{FpBaselineStatusActive, FpBaselineStatusStale}
	ids, err := fpExactModelIDs(lockForUpdate(tx).Model(&FpBaseline{}).
		Where("model_key = ? AND source_type = ? AND id <> ? AND status IN ?", modelKey, sourceType, exceptID, superseded), modelKey)
	if err != nil || len(ids) == 0 {
		return err
	}
	return tx.Model(&FpBaseline{}).Where("id IN ? AND status IN ?", ids, superseded).
		Update("status", FpBaselineStatusSuperseded).Error
}

// ActivateFpBaseline writes fields to the baseline, marks it active and
// supersedes the other active and stale baselines of the same model and
// source type, in one transaction. It returns gorm.ErrRecordNotFound when id
// does not exist.
func ActivateFpBaseline(id int64, fields map[string]any) error {
	return ActivateFpBaselineTx(id, fields, nil)
}

// ActivateFpBaselineTx is ActivateFpBaseline with a hook that runs inside
// the activation transaction after the baseline is active and the others are
// superseded. The hook gets the full activated row; it appends the
// baseline's transparency log entries and writes their indexes itself. A
// hook error rolls the activation back.
func ActivateFpBaselineTx(id int64, fields map[string]any, hook func(tx *gorm.DB, b *FpBaseline) error) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		return ActivateFpBaselineInTx(tx, id, fields, hook)
	})
}

// ActivateFpBaselineInTx is ActivateFpBaselineTx inside the caller's
// transaction tx, which then holds the baseline row locks (fp_baselines
// comes before fp_probe_batches in the lock order).
func ActivateFpBaselineInTx(tx *gorm.DB, id int64, fields map[string]any, hook func(tx *gorm.DB, b *FpBaseline) error) error {
	updates, err := fpUpdateColumns(&FpBaseline{}, fields)
	if err != nil {
		return err
	}
	updates["status"] = FpBaselineStatusActive
	var baseline FpBaseline
	if err := lockForUpdate(tx).Select("id", "model_key", "source_type").First(&baseline, "id = ?", id).Error; err != nil {
		return err
	}
	if err := tx.Model(&FpBaseline{}).Where("id = ?", id).Updates(updates).Error; err != nil {
		return err
	}
	if err := supersedeFpBaselines(tx, baseline.ModelKey, baseline.SourceType, id); err != nil {
		return err
	}
	if hook == nil {
		return nil
	}
	var activated FpBaseline
	if err := tx.First(&activated, "id = ?", id).Error; err != nil {
		return err
	}
	return hook(tx, &activated)
}

// ---------------------------------------------------------------------------
// Probe batches
// ---------------------------------------------------------------------------

// FpProbeBatchFilter selects batches; empty fields match everything, and
// the model key matches exactly.
type FpProbeBatchFilter struct {
	Layer      string
	ModelKey   string
	Status     string
	BaselineID int64
}

func (f FpProbeBatchFilter) where(query *gorm.DB) *gorm.DB {
	if f.Layer != "" {
		query = query.Where("layer = ?", f.Layer)
	}
	if f.ModelKey != "" {
		query = query.Where("model_key = ?", f.ModelKey)
	}
	if f.Status != "" {
		query = query.Where("status = ?", f.Status)
	}
	if f.BaselineID != 0 {
		query = query.Where("baseline_id = ?", f.BaselineID)
	}
	return query
}

// exact drops the batches whose model key equals f.ModelKey only under the
// collation.
func (f FpProbeBatchFilter) exact(batches []FpProbeBatch) []FpProbeBatch {
	if f.ModelKey == "" {
		return batches
	}
	return slices.DeleteFunc(batches, func(b FpProbeBatch) bool { return b.ModelKey != f.ModelKey })
}

// CreateFpProbeBatch inserts b with tx (DB or a transaction), setting
// CreatedAt when it is 0.
func CreateFpProbeBatch(tx *gorm.DB, b *FpProbeBatch) error {
	if b.BatchId == "" {
		return errors.New("fp_probe_batches.batch_id is required")
	}
	if b.CreatedAt == 0 {
		b.CreatedAt = common.GetTimestamp()
	}
	return tx.Create(b).Error
}

// ListFpProbeBatches pages through the batches that match filter, oldest
// first, with the total count. Content is not loaded; read it with
// GetFpProbeBatchByBatchID. num <= 0 returns every row from start on.
func ListFpProbeBatches(filter FpProbeBatchFilter, start, num int) ([]FpProbeBatch, int64, error) {
	query := filter.where(DB.Model(&FpProbeBatch{}))
	if filter.ModelKey != "" {
		// Filtered and paged here, where the key compares exactly.
		batches := []FpProbeBatch{}
		if err := query.Omit("content").Order("id").Find(&batches).Error; err != nil {
			return nil, 0, err
		}
		batches = filter.exact(batches)
		return pageFpRows(batches, start, num), int64(len(batches)), nil
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	batches := []FpProbeBatch{}
	err := paginateFp(query.Omit("content").Order("id"), start, num).Find(&batches).Error
	return batches, total, err
}

// GetFpProbeBatchByBatchID returns the batch with its content, or
// gorm.ErrRecordNotFound.
func GetFpProbeBatchByBatchID(batchID string) (*FpProbeBatch, error) {
	var batch FpProbeBatch
	if err := DB.First(&batch, "batch_id = ?", batchID).Error; err != nil {
		return nil, err
	}
	return &batch, nil
}

// UpdateFpProbeBatchStatus moves a batch from fromStatus to toStatus and
// writes fields (timestamps, content, log indexes) in the same statement. It
// reports false, without an error, when the batch is missing or no longer in
// fromStatus, so two nodes cannot both make the same transition. The batch
// lifecycle uses it to activate and retire batches.
func UpdateFpProbeBatchStatus(batchID, fromStatus, toStatus string, fields map[string]any) (bool, error) {
	return UpdateFpProbeBatchStatusTx(DB, batchID, fromStatus, toStatus, fields)
}

// UpdateFpProbeBatchStatusTx is UpdateFpProbeBatchStatus with tx (DB or a
// transaction): the commit and the reveal of a batch change it in the
// transaction that appends their log entry.
func UpdateFpProbeBatchStatusTx(tx *gorm.DB, batchID, fromStatus, toStatus string, fields map[string]any) (bool, error) {
	if fromStatus == toStatus {
		return false, fmt.Errorf("fp_probe_batches: status transition %s -> %s does not change the status", fromStatus, toStatus)
	}
	updates, err := fpUpdateColumns(&FpProbeBatch{}, fields)
	if err != nil {
		return false, err
	}
	updates["status"] = toStatus
	result := tx.Model(&FpProbeBatch{}).Where("batch_id = ? AND status = ?", batchID, fromStatus).Updates(updates)
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected == 1, nil
}

// ReviewFpDraftBatch records the human spot check of a draft batch that has
// none yet: reviewed_at and reviewed_by (the root user's id). It reports
// false, without an error, when the batch is missing, no longer a draft or
// already reviewed, so a review is recorded once.
func ReviewFpDraftBatch(tx *gorm.DB, batchID string, reviewedAt int64, reviewer int) (bool, error) {
	if reviewedAt <= 0 {
		return false, errors.New("fp_probe_batches: a review needs its time")
	}
	updates, err := fpUpdateColumns(&FpProbeBatch{}, map[string]any{"reviewed_at": reviewedAt, "reviewed_by": reviewer})
	if err != nil {
		return false, err
	}
	result := tx.Model(&FpProbeBatch{}).
		Where("batch_id = ? AND status = ? AND reviewed_at = ?", batchID, FpBatchStatusDraft, 0).Updates(updates)
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected == 1, nil
}

// ---------------------------------------------------------------------------
// Runs
// ---------------------------------------------------------------------------

// CreateFpRun inserts r with CreateFpRunTx in a transaction of its own.
func CreateFpRun(r *FpRun) error {
	return DB.Transaction(func(tx *gorm.DB) error { return CreateFpRunTx(tx, r) })
}

// CreateFpRunTx inserts r with tx, setting CreatedAt when it is 0 and Status
// to pending when it is empty. A run with an AuditTargetId first locks that
// target row, as DeleteFpAuditTarget does, so a delete either sees the new
// run or has removed the target before, and then the run is refused with
// gorm.ErrRecordNotFound. The target lock comes after the model status row
// in the canonical order; DeleteFpAuditTarget takes no other lock.
func CreateFpRunTx(tx *gorm.DB, r *FpRun) error {
	if r.AuditTargetId != 0 {
		var targets []FpAuditTarget
		if err := lockForUpdate(tx).Select("id").Where("id = ?", r.AuditTargetId).Find(&targets).Error; err != nil {
			return err
		}
		if len(targets) == 0 {
			return fmt.Errorf("fp_runs: audit target %d: %w", r.AuditTargetId, gorm.ErrRecordNotFound)
		}
	}
	if r.Status == "" {
		r.Status = FpRunStatusPending
	}
	if r.CreatedAt == 0 {
		r.CreatedAt = common.GetTimestamp()
	}
	return tx.Create(r).Error
}

// UpdateFpRun writes the given columns (zero values included).
func UpdateFpRun(id int64, fields map[string]any) error {
	return UpdateFpRunTx(DB, id, fields)
}

// UpdateFpRunTx is UpdateFpRun with tx (DB or a transaction).
func UpdateFpRunTx(tx *gorm.DB, id int64, fields map[string]any) error {
	if len(fields) == 0 {
		return nil
	}
	columns, err := fpUpdateColumns(&FpRun{}, fields)
	if err != nil {
		return err
	}
	return tx.Model(&FpRun{}).Where("id = ?", id).Updates(columns).Error
}

// RaiseFpRunCostEstimate sets the run's cost_estimate to usd unless it is
// already at least usd: it only ever raises the value, so a spending
// ceiling written ahead of a request is never lowered by a late write.
func RaiseFpRunCostEstimate(id int64, usd float64) error {
	if math.IsNaN(usd) || math.IsInf(usd, 0) {
		return errors.New("fp_runs.cost_estimate must be a finite number")
	}
	return DB.Model(&FpRun{}).Where("id = ? AND cost_estimate < ?", id, usd).Update("cost_estimate", usd).Error
}

// GetFpRun returns gorm.ErrRecordNotFound when id does not exist.
func GetFpRun(id int64) (*FpRun, error) {
	return GetFpRunTx(DB, id)
}

// GetFpRunTx is GetFpRun read with tx (DB or a transaction), without a lock.
func GetFpRunTx(tx *gorm.DB, id int64) (*FpRun, error) {
	var run FpRun
	if err := tx.First(&run, "id = ?", id).Error; err != nil {
		return nil, err
	}
	return &run, nil
}

// ListFpRuns pages through the runs of kind (an empty kind for every
// kind) and of modelKey (an empty key for every model), newest first, with
// the total count. The model key matches under the column's collation
// (case-insensitive on MySQL), which two audit targets cannot differ by.
// LayerResults is not loaded; read one run with GetFpRun. num <= 0 returns
// every row from start on.
func ListFpRuns(kind, modelKey string, start, num int) ([]FpRun, int64, error) {
	query := DB.Model(&FpRun{})
	if kind != "" {
		query = query.Where("kind = ?", kind)
	}
	if modelKey != "" {
		query = query.Where("model_key = ?", modelKey)
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	runs := []FpRun{}
	err := paginateFp(query.Omit("layer_results").Order("id DESC"), start, num).Find(&runs).Error
	return runs, total, err
}

// ---------------------------------------------------------------------------
// Probe results
// ---------------------------------------------------------------------------

// InsertFpProbeResults inserts results with tx (DB or a transaction) in
// statements of at most 500 rows, setting CreatedAt where it is 0. Ids are
// written back.
func InsertFpProbeResults(tx *gorm.DB, results []FpProbeResult) error {
	if len(results) == 0 {
		return nil
	}
	now := common.GetTimestamp()
	for i := range results {
		if results[i].CreatedAt == 0 {
			results[i].CreatedAt = now
		}
	}
	// CreateInBatches wraps the statements in a transaction itself when there
	// is more than one and tx is not one already.
	return tx.CreateInBatches(results, fpProbeResultInsertBatchSize).Error
}

// ListFpProbeResults returns the results of a run in insertion order; an
// empty layer or source matches every value.
func ListFpProbeResults(runID int64, layer, source string) ([]FpProbeResult, error) {
	query := DB.Where("run_id = ?", runID)
	if layer != "" {
		query = query.Where("layer = ?", layer)
	}
	if source != "" {
		query = query.Where("source = ?", source)
	}
	results := []FpProbeResult{}
	err := query.Order("id").Find(&results).Error
	return results, err
}

// ---------------------------------------------------------------------------
// Evaluation results
// ---------------------------------------------------------------------------

// InsertFpEvalResults inserts results with tx (DB or a transaction) in one
// statement, setting CreatedAt where it is 0. Ids are written back.
func InsertFpEvalResults(tx *gorm.DB, results []FpEvalResult) error {
	if len(results) == 0 {
		return nil
	}
	now := common.GetTimestamp()
	for i := range results {
		if results[i].CreatedAt == 0 {
			results[i].CreatedAt = now
		}
	}
	return tx.Create(&results).Error
}

// GetFpEvalResult returns the evaluation result with the given id, or
// (nil, nil).
func GetFpEvalResult(id int64) (*FpEvalResult, error) {
	var results []FpEvalResult
	if err := DB.Where("id = ?", id).Limit(1).Find(&results).Error; err != nil {
		return nil, err
	}
	if len(results) == 0 {
		return nil, nil
	}
	return &results[0], nil
}

// ListFpEvalResults returns the evaluation results of a baseline (every
// result when baselineID is 0), in insertion order.
func ListFpEvalResults(baselineID int64) ([]FpEvalResult, error) {
	query := DB.Model(&FpEvalResult{})
	if baselineID != 0 {
		query = query.Where("baseline_id = ?", baselineID)
	}
	results := []FpEvalResult{}
	err := query.Order("id").Find(&results).Error
	return results, err
}

// ---------------------------------------------------------------------------
// Baselines (phase 2: freshness)
// ---------------------------------------------------------------------------

// MarkFpBaselineStaleTx moves an active baseline to stale and records when
// and why. It reports false, without an error, when the baseline is missing
// or no longer active.
func MarkFpBaselineStaleTx(tx *gorm.DB, id int64, reason string, at int64) (bool, error) {
	result := tx.Model(&FpBaseline{}).
		Where("id = ? AND status = ?", id, FpBaselineStatusActive).
		Updates(map[string]any{
			"status":       FpBaselineStatusStale,
			"stale_at":     at,
			"stale_reason": truncateFpColumn(reason, 64),
		})
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected == 1, nil
}

// UpdateFpBaselineVerifiedTx records a passed drift check of the baseline.
func UpdateFpBaselineVerifiedTx(tx *gorm.DB, id, verifiedAt, driftRunID int64) error {
	return tx.Model(&FpBaseline{}).Where("id = ?", id).
		Updates(map[string]any{"verified_at": verifiedAt, "drift_run_id": driftRunID}).Error
}

// ---------------------------------------------------------------------------
// Audit targets
// ---------------------------------------------------------------------------

// CreateFpAuditTarget inserts t, filling an empty PublicName with ModelKey
// and setting the timestamps. When another target has the model key or the
// public name up to case, accents, compatibility forms and trailing spaces,
// or the model key so differs from one with a status row, reference or
// baseline, the refusal is a *common.Message with the key of
// ErrFpAuditTargetModelTaken, ErrFpAuditTargetPublicNameTaken or
// ErrFpAuditTargetModelRecorded.
func CreateFpAuditTarget(t *FpAuditTarget) error {
	if t.ModelKey == "" {
		return errors.New("fp_audit_targets.model_key is required")
	}
	if t.PublicName == "" {
		t.PublicName = t.ModelKey
	}
	if err := fpAuditTargetTaken(DB, 0, t.ModelKey, t.PublicName); err != nil {
		return err
	}
	now := common.GetTimestamp()
	if t.CreatedAt == 0 {
		t.CreatedAt = now
	}
	t.UpdatedAt = now
	err := DB.Create(t).Error
	if err != nil {
		// A concurrent create that passed the check fails on a unique index.
		return fpAuditTargetSaveError(0, t.ModelKey, t.PublicName, err)
	}
	return nil
}

// UpdateFpAuditTarget writes the given columns (zero values included) and
// updated_at. An empty public_name is replaced by the target's model key. It
// returns gorm.ErrRecordNotFound when id does not exist, and the refusals of
// CreateFpAuditTarget for the new model key or public name. A new model key
// is refused with the key of ErrFpAuditTargetBusy while a pending or running
// run audits the target. A field may be named by its column or its struct
// field; the fold columns cannot be set.
func UpdateFpAuditTarget(id int64, fields map[string]any) error {
	updates, err := fpUpdateColumns(&FpAuditTarget{}, fields)
	if err != nil {
		return err
	}
	for _, column := range []string{"model_key_fold", "public_name_fold"} {
		if _, ok := updates[column]; ok {
			return fmt.Errorf("fp_audit_targets.%s is derived from its key", column)
		}
	}
	// The keys the update gives the row; "" for one it leaves alone.
	var modelKey, publicName string
	err = DB.Transaction(func(tx *gorm.DB) error {
		var target FpAuditTarget
		if err := lockForUpdate(tx).First(&target, "id = ?", id).Error; err != nil {
			return err
		}
		if value, ok := updates["model_key"]; ok {
			key, _ := value.(string)
			if key == "" {
				return errors.New("fp_audit_targets.model_key is required")
			}
			// A pending run would keep the old key and a running run's
			// tick reloads its target by key, so the key changes only
			// while no run is active.
			if key != target.ModelKey {
				var active int64
				if err := tx.Model(&FpRun{}).
					Where("audit_target_id = ? AND status IN ?", id, fpRunActiveStatuses).
					Count(&active).Error; err != nil {
					return err
				}
				if active > 0 {
					return common.NewMessage(ErrFpAuditTargetBusy.Key, map[string]any{"id": id})
				}
			}
			modelKey, target.ModelKey = key, key
			updates["model_key_fold"] = fpFoldedKeyHash(key)
		}
		if value, ok := updates["public_name"]; ok {
			name, isText := value.(string)
			if !isText {
				return errors.New("fp_audit_targets.public_name must be a text")
			}
			if name == "" {
				name = target.ModelKey
			}
			publicName = name
			updates["public_name"] = name
			updates["public_name_fold"] = fpFoldedKeyHash(name)
		}
		if err := fpAuditTargetTaken(tx, id, modelKey, publicName); err != nil {
			return err
		}
		updates["updated_at"] = common.GetTimestamp()
		return tx.Model(&FpAuditTarget{}).Where("id = ?", id).Updates(updates).Error
	})
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return fpAuditTargetSaveError(id, modelKey, publicName, err)
	}
	return err
}

// fpAuditTargetTaken returns the refusal for a target other than exceptID
// (0 for none) that has modelKey or publicName ("" to skip one) up to
// case, accents, compatibility forms and trailing spaces, and nil when
// there is none. It also matches on the key itself, which MySQL compares
// under its collation, so a key that the fold misses but the collation
// joins is refused with the same message. Then it refuses a modelKey that
// differs from the key of a status row, reference or baseline but has its
// fold or equals it under the collation: on MySQL the two keys would share
// those rows, so the refusal keeps every database alike.
func fpAuditTargetTaken(tx *gorm.DB, exceptID int64, modelKey, publicName string) error {
	for _, check := range []struct {
		column, value, param string
		refusal              *common.Message
	}{
		{"model_key", modelKey, "model", ErrFpAuditTargetModelTaken},
		{"public_name", publicName, "name", ErrFpAuditTargetPublicNameTaken},
	} {
		if check.value == "" {
			continue
		}
		var taken []string
		if err := tx.Model(&FpAuditTarget{}).
			Where("id <> ? AND ("+check.column+"_fold = ? OR "+check.column+" = ?)",
				exceptID, fpFoldedKeyHash(check.value), check.value).
			Limit(1).Pluck(check.column, &taken).Error; err != nil {
			return err
		}
		if len(taken) > 0 {
			return common.NewMessage(check.refusal.Key, map[string]any{check.param: taken[0]})
		}
	}
	if modelKey == "" {
		return nil
	}
	// Every key is read, oldest row first: SELECT DISTINCT would itself
	// merge such keys on MySQL.
	fold := fpFoldedKeyHash(modelKey)
	for _, table := range []any{&FpModelStatus{}, &FpReference{}, &FpBaseline{}} {
		var keys, collated []string
		if err := tx.Model(table).Order("id").Pluck("model_key", &keys).Error; err != nil {
			return err
		}
		if err := tx.Model(table).Where("model_key = ?", modelKey).Pluck("model_key", &collated).Error; err != nil {
			return err
		}
		checked := map[string]bool{modelKey: true}
		for _, key := range keys {
			if checked[key] {
				continue
			}
			checked[key] = true
			if slices.Contains(collated, key) || fpFoldedKeyHash(key) == fold {
				return common.NewMessage(ErrFpAuditTargetModelRecorded.Key, map[string]any{"model": modelKey, "other": key})
			}
		}
	}
	return nil
}

// fpAuditTargetSaveError turns a failed save of target id (0 for a create)
// into the refusal of fpAuditTargetTaken when, after the rollback, another
// target holds the model key or public name; otherwise it returns err.
func fpAuditTargetSaveError(id int64, modelKey, publicName string, err error) error {
	var message *common.Message
	if errors.As(err, &message) {
		return err
	}
	var refusal *common.Message
	if errors.As(fpAuditTargetTaken(DB, id, modelKey, publicName), &refusal) {
		return refusal
	}
	return err
}

// GetFpAuditTarget returns gorm.ErrRecordNotFound when id does not exist.
func GetFpAuditTarget(id int64) (*FpAuditTarget, error) {
	return GetFpAuditTargetTx(DB, id)
}

// GetFpAuditTargetTx is GetFpAuditTarget read with tx (DB or a
// transaction), without a lock.
func GetFpAuditTargetTx(tx *gorm.DB, id int64) (*FpAuditTarget, error) {
	var target FpAuditTarget
	if err := tx.First(&target, "id = ?", id).Error; err != nil {
		return nil, err
	}
	return &target, nil
}

// GetFpAuditTargetByModel returns the target of exactly modelKey, or
// (nil, nil).
func GetFpAuditTargetByModel(modelKey string) (*FpAuditTarget, error) {
	return GetFpAuditTargetByModelTx(DB, modelKey)
}

// GetFpAuditTargetByModelTx is GetFpAuditTargetByModel read with tx (DB or
// a transaction).
func GetFpAuditTargetByModelTx(tx *gorm.DB, modelKey string) (*FpAuditTarget, error) {
	target, err := findFpAuditTargetTx(tx, "model_key_fold = ?", fpFoldedKeyHash(modelKey))
	if err != nil || target == nil || target.ModelKey != modelKey {
		return nil, err
	}
	return target, nil
}

// GetFpAuditTargetByPublicName returns the target sent under exactly name,
// or (nil, nil).
func GetFpAuditTargetByPublicName(name string) (*FpAuditTarget, error) {
	target, err := findFpAuditTarget("public_name_fold = ?", fpFoldedKeyHash(name))
	if err != nil || target == nil || target.PublicName != name {
		return nil, err
	}
	return target, nil
}

func findFpAuditTarget(condition string, value string) (*FpAuditTarget, error) {
	return findFpAuditTargetTx(DB, condition, value)
}

// findFpAuditTargetTx is findFpAuditTarget read with tx (DB or a
// transaction).
func findFpAuditTargetTx(tx *gorm.DB, condition string, value string) (*FpAuditTarget, error) {
	var targets []FpAuditTarget
	if err := tx.Where(condition, value).Limit(1).Find(&targets).Error; err != nil {
		return nil, err
	}
	if len(targets) == 0 {
		return nil, nil
	}
	return &targets[0], nil
}

// ListFpAuditTargets returns the targets ordered by id; enabledOnly leaves
// out the disabled ones.
func ListFpAuditTargets(enabledOnly bool) ([]FpAuditTarget, error) {
	return ListFpAuditTargetsTx(DB, enabledOnly)
}

// ListFpAuditTargetsTx is ListFpAuditTargets read with tx.
func ListFpAuditTargetsTx(tx *gorm.DB, enabledOnly bool) ([]FpAuditTarget, error) {
	query := tx.Model(&FpAuditTarget{})
	if enabledOnly {
		query = query.Where("enabled = ?", true)
	}
	targets := []FpAuditTarget{}
	err := query.Order("id").Find(&targets).Error
	return targets, err
}

// HasFpDeepAuditTargets reports whether any target has deep comparison on
// or waiting for its baseline.
func HasFpDeepAuditTargets() (bool, error) {
	var ids []int64
	err := DB.Model(&FpAuditTarget{}).Where("enabled = ? OR pending_enable = ?", true, true).Limit(1).Pluck("id", &ids).Error
	return len(ids) > 0, err
}

// HasFpAuditTargets reports whether any audit target exists.
func HasFpAuditTargets() (bool, error) {
	var ids []int64
	err := DB.Model(&FpAuditTarget{}).Limit(1).Pluck("id", &ids).Error
	return len(ids) > 0, err
}

// ListFpModelsNotServedByEveryGroup returns those of names that some group
// of groups does not serve through an enabled ability, compared by exact
// name, in the order of names.
func ListFpModelsNotServedByEveryGroup(names, groups []string) ([]string, error) {
	if len(names) == 0 || len(groups) == 0 {
		return nil, nil
	}
	var abilities []Ability
	if err := DB.Where(map[string]any{"group": groups, "model": names, "enabled": true}).Find(&abilities).Error; err != nil {
		return nil, err
	}
	served := make(map[string]map[string]bool, len(names))
	for _, a := range abilities {
		if served[a.Model] == nil {
			served[a.Model] = map[string]bool{}
		}
		served[a.Model][a.Group] = true
	}
	var missing []string
	for _, name := range names {
		for _, group := range groups {
			if !served[name][group] {
				missing = append(missing, name)
				break
			}
		}
	}
	return missing, nil
}

// DeleteFpAuditTarget deletes a target unless a pending or running run
// audits it: the refusal is a *common.Message with the key of
// ErrFpAuditTargetDeleteBusy naming the oldest such run. In the same
// transaction the target's pending and running quick checks are cancelled;
// finished ones stay until retention. Deleting an id that does not exist is
// not an error. Finished runs keep their audit_target_id. The target row is
// locked before the runs are counted, so a run that CreateFpRunTx adds
// concurrently is either counted or refused.
func DeleteFpAuditTarget(id int64) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		var targets []FpAuditTarget
		if err := lockForUpdate(tx).Select("id", "public_name").Where("id = ?", id).Find(&targets).Error; err != nil {
			return err
		}
		if len(targets) == 0 {
			return nil
		}
		var active []int64
		if err := tx.Model(&FpRun{}).
			Where("audit_target_id = ? AND status IN ?", id, fpRunActiveStatuses).
			Order("id").Limit(1).Pluck("id", &active).Error; err != nil {
			return err
		}
		if len(active) > 0 {
			return common.NewMessage(ErrFpAuditTargetDeleteBusy.Key,
				map[string]any{"id": id, "name": targets[0].PublicName, "run": active[0]})
		}
		if err := CancelFpQuickChecksOfTargetTx(tx, id); err != nil {
			return err
		}
		return tx.Where("id = ?", id).Delete(&FpAuditTarget{}).Error
	})
}

// ---------------------------------------------------------------------------
// Run requests
// ---------------------------------------------------------------------------

// InsertFpRunRequests inserts planned rows with tx in statements of at most
// 500 rows, setting CreatedAt where it is 0 and Status to planned where it is
// empty. Ids are written back.
func InsertFpRunRequests(tx *gorm.DB, rows []FpRunRequest) error {
	if len(rows) == 0 {
		return nil
	}
	now := common.GetTimestamp()
	for i := range rows {
		if rows[i].CreatedAt == 0 {
			rows[i].CreatedAt = now
		}
		if rows[i].Status == "" {
			rows[i].Status = FpRunRequestStatusPlanned
		}
	}
	return tx.CreateInBatches(rows, fpProbeResultInsertBatchSize).Error
}

// InsertSentFpRunRequestChild inserts a further call of a compound slot as
// already sent (attempts 1), before the call is made: the claim-before-send
// of a child row. row.ParentSeq must name the planned row's Seq. SentAt is
// set to now when it is 0.
func InsertSentFpRunRequestChild(tx *gorm.DB, row *FpRunRequest) error {
	if row.ParentSeq <= 0 || row.Seq <= 0 {
		return errors.New("fp_run_requests: a child row needs parent_seq and seq")
	}
	now := common.GetTimestamp()
	row.Status = FpRunRequestStatusSent
	row.Attempts = 1
	if row.SentAt == 0 {
		row.SentAt = now
	}
	if row.CreatedAt == 0 {
		row.CreatedAt = now
	}
	return tx.Create(row).Error
}

// ListDueFpRunRequests returns the planned, non-conditional rows of the runs
// due at or before until, in due order.
func ListDueFpRunRequests(runIDs []int64, until int64, limit int) ([]FpRunRequest, error) {
	rows := []FpRunRequest{}
	if len(runIDs) == 0 {
		return rows, nil
	}
	query := DB.Where("run_id IN ? AND parent_seq = 0 AND status = ? AND conditional = ? AND due_at <= ?",
		runIDs, FpRunRequestStatusPlanned, false, until).
		Order("due_at, id")
	if limit > 0 {
		query = query.Limit(limit)
	}
	err := query.Find(&rows).Error
	return rows, err
}

// ClaimFpRunRequest marks a planned row sent for attempt (1 for the first
// send), before the request is written. It reports false, without an error,
// when another worker claimed the row or the row is not at attempt-1.
func ClaimFpRunRequest(tx *gorm.DB, id int64, attempt int, now int64) (bool, error) {
	if attempt < 1 {
		return false, errors.New("fp_run_requests: attempt starts at 1")
	}
	result := tx.Model(&FpRunRequest{}).
		Where("id = ? AND status = ? AND attempts = ?", id, FpRunRequestStatusPlanned, attempt-1).
		Updates(map[string]any{"status": FpRunRequestStatusSent, "attempts": attempt, "sent_at": now})
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected == 1, nil
}

// CompleteFpRunRequest writes the outcome of attempt to a sent row. fields
// must move the row out of sent (answered, failed, skipped, or planned for a
// retry). It reports false, without an error, when the row is no longer sent
// under that attempt: a writer that lost its lease cannot overwrite a newer
// attempt.
func CompleteFpRunRequest(tx *gorm.DB, id int64, attempt int, fields map[string]any) (bool, error) {
	columns, err := fpUpdateColumns(&FpRunRequest{}, fields)
	if err != nil {
		return false, err
	}
	status, _ := columns["status"].(string)
	if status == "" || status == FpRunRequestStatusSent {
		return false, errors.New("fp_run_requests: completing a request must change its status")
	}
	result := tx.Model(&FpRunRequest{}).
		Where("id = ? AND status = ? AND attempts = ?", id, FpRunRequestStatusSent, attempt).
		Updates(columns)
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected == 1, nil
}

// ListFpRunRequests returns every row of a run, planned rows and their
// children in (parent_seq, seq) order.
func ListFpRunRequests(runID int64) ([]FpRunRequest, error) {
	rows := []FpRunRequest{}
	err := DB.Where("run_id = ?", runID).Order("parent_seq, seq").Find(&rows).Error
	return rows, err
}

// FpRunRequestCharges counts the written requests of a run (rows with a
// send time), on the audited side (audited and filler rows) and the
// reference side, and how many of each were charged an estimate. Filler,
// FillerEstimated, FillerTokens and FillerUSD are the filler rows among the
// audited side's, with their tokens and USD: the settlement books them on
// the filler line.
type FpRunRequestCharges struct {
	Audited, AuditedEstimated     int64
	Reference, ReferenceEstimated int64
	Filler, FillerEstimated       int64
	FillerTokens                  int64
	FillerUSD                     float64
}

// CountFpRunRequestCharges counts the run's written requests with tx (the
// settlement of the run's finalize transaction).
func CountFpRunRequestCharges(tx *gorm.DB, runID int64) (FpRunRequestCharges, error) {
	var rows []struct {
		SlotRole  string
		Estimated bool
		Total     int64
		Tokens    int64
		Usd       float64
	}
	if err := tx.Model(&FpRunRequest{}).
		Select("slot_role, estimated, COUNT(*) AS total, COALESCE(SUM(input_tokens + output_tokens), 0) AS tokens, COALESCE(SUM(cost_usd), 0) AS usd").
		Where("run_id = ? AND sent_at > 0", runID).Group("slot_role, estimated").Scan(&rows).Error; err != nil {
		return FpRunRequestCharges{}, err
	}
	var c FpRunRequestCharges
	for _, row := range rows {
		total, estimated := &c.Audited, &c.AuditedEstimated
		if row.SlotRole == FpSlotRoleReference {
			total, estimated = &c.Reference, &c.ReferenceEstimated
		}
		*total += row.Total
		if row.Estimated {
			*estimated += row.Total
		}
		if row.SlotRole == FpSlotRoleFiller {
			c.Filler += row.Total
			if row.Estimated {
				c.FillerEstimated += row.Total
			}
			c.FillerTokens += row.Tokens
			c.FillerUSD += row.Usd
		}
	}
	return c, nil
}

// ListStaleFpRunRequests returns the rows of the runs whose outcome was
// lost before before: rows sent before it without an outcome, and further
// calls of compound slots (child rows) left planned for a retry due before
// it, whose worker is gone.
func ListStaleFpRunRequests(runIDs []int64, before int64) ([]FpRunRequest, error) {
	rows := []FpRunRequest{}
	if len(runIDs) == 0 {
		return rows, nil
	}
	err := DB.Where("run_id IN ? AND ((status = ? AND sent_at < ?) OR (status = ? AND parent_seq > 0 AND due_at < ?))",
		runIDs, FpRunRequestStatusSent, before, FpRunRequestStatusPlanned, before).
		Order("id").Find(&rows).Error
	return rows, err
}

// FailPlannedFpRunRequest fails a child row left planned for a retry that
// will not be made (the retry was refused, or its worker is gone) with
// fields, which must set the failed status. It reports false, without an
// error, when the row is no longer planned at attempts.
func FailPlannedFpRunRequest(tx *gorm.DB, id int64, attempts int, fields map[string]any) (bool, error) {
	columns, err := fpUpdateColumns(&FpRunRequest{}, fields)
	if err != nil {
		return false, err
	}
	if status, _ := columns["status"].(string); status != FpRunRequestStatusFailed {
		return false, errors.New("fp_run_requests: a planned row can only be failed")
	}
	result := tx.Model(&FpRunRequest{}).
		Where("id = ? AND status = ? AND attempts = ?", id, FpRunRequestStatusPlanned, attempts).
		Updates(columns)
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected == 1, nil
}

// ActivateFpRunRequest turns a conditional planned row (a spare) into an
// ordinary planned row due at dueAt. It reports false, without an error,
// when the row is not a conditional planned row.
func ActivateFpRunRequest(id, dueAt int64) (bool, error) {
	result := DB.Model(&FpRunRequest{}).
		Where("id = ? AND status = ? AND conditional = ?", id, FpRunRequestStatusPlanned, true).
		Updates(map[string]any{"conditional": false, "due_at": dueAt})
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected == 1, nil
}

// SkipPlannedFpRunRequests marks the run's remaining planned rows skipped,
// conditional ones included, and returns how many it changed.
func SkipPlannedFpRunRequests(tx *gorm.DB, runID int64) (int64, error) {
	result := tx.Model(&FpRunRequest{}).
		Where("run_id = ? AND status = ?", runID, FpRunRequestStatusPlanned).
		Updates(map[string]any{"status": FpRunRequestStatusSkipped, "done_at": common.GetTimestamp()})
	return result.RowsAffected, result.Error
}

// SkipPlannedFpRunRequestsOfLayer marks the run's remaining planned rows of
// layer skipped and returns how many it changed.
func SkipPlannedFpRunRequestsOfLayer(tx *gorm.DB, runID int64, layer string) (int64, error) {
	result := tx.Model(&FpRunRequest{}).
		Where("run_id = ? AND layer = ? AND status = ?", runID, layer, FpRunRequestStatusPlanned).
		Updates(map[string]any{"status": FpRunRequestStatusSkipped, "done_at": common.GetTimestamp()})
	return result.RowsAffected, result.Error
}

// DeleteFpRunRequestsOfRunsFinishedBefore deletes up to limit request rows
// of runs that finished before cut, and returns how many it deleted. Rows of
// a run that still waits for its log entry are kept. The ids are selected
// first and deleted by id list, two statements, because MySQL refuses LIMIT
// inside an IN subquery.
func DeleteFpRunRequestsOfRunsFinishedBefore(cut int64, limit int) (int64, error) {
	if limit <= 0 {
		return 0, nil
	}
	finishedRuns := DB.Model(&FpRun{}).Select("id").
		Where("status IN ? AND finished_at > 0 AND finished_at < ?", fpRunFinishedStatuses, cut).
		Where("NOT (kind IN ? AND network_policy <> ? AND probes_sent > 0 AND log_index = ?)",
			fpLoggedRunKinds, FpNetworkPolicyLab, FpLogIndexNone)
	var ids []int64
	if err := DB.Model(&FpRunRequest{}).Where("run_id IN (?)", finishedRuns).
		Order("id").Limit(limit).Pluck("id", &ids).Error; err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	result := DB.Where("id IN ?", ids).Delete(&FpRunRequest{})
	return result.RowsAffected, result.Error
}

// ---------------------------------------------------------------------------
// Runs (phase 2: scheduling, usage and state)
// ---------------------------------------------------------------------------

// FpRunUsageDelta is what one charged request adds to its run: the audited
// side's tokens and estimated USD (tokens_used, cost_estimate), the
// reference side's (ref_tokens_used, ref_cost_usd), and the probes written
// (probes_sent).
type FpRunUsageDelta struct {
	Tokens     int64
	CostUsd    float64
	RefTokens  int64
	RefCostUsd float64
	ProbesSent int
}

// ClaimPendingFpRun moves a pending run to running and sets started_at and
// heartbeat_at. It reports false, without an error, when the run is not
// pending (another node started or cancelled it).
func ClaimPendingFpRun(tx *gorm.DB, id, now int64) (bool, error) {
	result := tx.Model(&FpRun{}).
		Where("id = ? AND status = ?", id, FpRunStatusPending).
		Updates(map[string]any{"status": FpRunStatusRunning, "started_at": now, "heartbeat_at": now})
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected == 1, nil
}

// fpRunBudgetColumns are the columns LockFpRunBudget reads.
var fpRunBudgetColumns = []string{"id", "kind", "status", "result", "model_key", "trigger_kind", "created_at", "started_at", "budget_day", "budget_line",
	"tokens_used", "cost_estimate", "ref_tokens_used", "ref_cost_usd", "reserved_tokens", "reserved_usd",
	"ref_reserved_tokens", "ref_reserved_usd", "settled_at", "progress"}

// LockFpRunBudget returns the kind, status, result, times, budget columns
// and progress of a run, locked until tx ends, or gorm.ErrRecordNotFound:
// the run row lock the budget guard and settlement take before the pool
// rows.
func LockFpRunBudget(tx *gorm.DB, id int64) (*FpRun, error) {
	var run FpRun
	if err := lockForUpdate(tx).Select(fpRunBudgetColumns).First(&run, "id = ?", id).Error; err != nil {
		return nil, err
	}
	return &run, nil
}

// ListActiveFpRunsOfModelTx returns the pending and running runs of kinds
// for the model, oldest first, read with tx. LayerResults is not loaded.
func ListActiveFpRunsOfModelTx(tx *gorm.DB, modelKey string, kinds []string) ([]FpRun, error) {
	runs := []FpRun{}
	if err := tx.Model(&FpRun{}).Where("model_key = ? AND kind IN ? AND status IN ?", modelKey, kinds, fpRunActiveStatuses).
		Omit("layer_results").Order("id").Find(&runs).Error; err != nil {
		return nil, err
	}
	return slices.DeleteFunc(runs, func(r FpRun) bool { return r.ModelKey != modelKey }), nil
}

// GetLatestDecidedFpRunTx returns the newest decided run of kind for the
// model (finished, outside the lab, with a result; by finished_at and id),
// or (nil, nil), read with tx. LayerResults is not loaded.
func GetLatestDecidedFpRunTx(tx *gorm.DB, modelKey, kind string) (*FpRun, error) {
	return fpFirstExactRun(tx, func() *gorm.DB {
		return fpDecidedRuns(tx.Model(&FpRun{})).Where("model_key = ? AND kind = ?", modelKey, kind).
			Order("finished_at DESC, id DESC")
	}, modelKey)
}

// fpChannelDiagnosisCondition selects the channel runs that diagnose their
// channel: pending or running, or started. A run cancelled before it
// started (refused at its start, or past its schedule) diagnosed nothing.
const fpChannelDiagnosisCondition = "(status IN ? OR started_at > 0)"

// ListFpChannelIDsByTriggerRefTx returns the channels of the model's channel
// runs with trigger_ref triggerRef that are pending or running or that
// started, ascending, read with tx.
func ListFpChannelIDsByTriggerRefTx(tx *gorm.DB, modelKey, triggerRef string) ([]int, error) {
	var rows []struct {
		ChannelId int
		ModelKey  string
	}
	err := tx.Model(&FpRun{}).Where("kind = ? AND model_key = ? AND trigger_ref = ?", FpRunKindChannel, modelKey, triggerRef).
		Where(fpChannelDiagnosisCondition, fpRunActiveStatuses).Select("channel_id", "model_key").Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	ids := []int{}
	for _, row := range rows {
		if row.ModelKey == modelKey {
			ids = append(ids, row.ChannelId)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

// ListFpChannelRunsByTriggerRefTx returns the model's channel runs with
// trigger_ref ref, by id, with their layer results, read with tx.
func ListFpChannelRunsByTriggerRefTx(tx *gorm.DB, modelKey, ref string) ([]FpRun, error) {
	runs := []FpRun{}
	if err := tx.Where("kind = ? AND model_key = ? AND trigger_ref = ?", FpRunKindChannel, modelKey, ref).
		Order("id").Find(&runs).Error; err != nil {
		return nil, err
	}
	return slices.DeleteFunc(runs, func(r FpRun) bool { return r.ModelKey != modelKey }), nil
}

// ListFpChannelRunResultsSinceTx returns the decided channel runs of
// exactly modelKey that finished at or after since (outside the lab, with
// a result), with id, model_key, result and finished_at only, read with tx.
func ListFpChannelRunResultsSinceTx(tx *gorm.DB, modelKey string, since int64) ([]FpRun, error) {
	runs := []FpRun{}
	if err := fpDecidedRuns(tx.Model(&FpRun{})).
		Where("kind = ? AND model_key = ? AND finished_at >= ?", FpRunKindChannel, modelKey, since).
		Select("id", "model_key", "result", "finished_at").Order("id").Find(&runs).Error; err != nil {
		return nil, err
	}
	return slices.DeleteFunc(runs, func(r FpRun) bool { return r.ModelKey != modelKey }), nil
}

// ListFpChannelRunResultsSinceByKeysTx returns the decided channel runs of
// modelKeys that finished at or after since, with id, model_key, result and
// finished_at only, read with tx: one statement per 500 keys. The database
// compares the keys (MySQL's collation folds case); the caller compares
// exactly.
func ListFpChannelRunResultsSinceByKeysTx(tx *gorm.DB, modelKeys []string, since int64) ([]FpRun, error) {
	runs := []FpRun{}
	for start := 0; start < len(modelKeys); start += fpEasyChunk {
		var chunk []FpRun
		if err := fpDecidedRuns(tx.Model(&FpRun{})).
			Where("kind = ? AND model_key IN ? AND finished_at >= ?", FpRunKindChannel, modelKeys[start:min(start+fpEasyChunk, len(modelKeys))], since).
			Select("id", "model_key", "result", "finished_at").Order("id").Find(&chunk).Error; err != nil {
			return nil, err
		}
		runs = append(runs, chunk...)
	}
	return runs, nil
}

// CountFpRunsCreatedBetweenTx counts the runs of kind for the model with
// trigger kind triggerKind created in [from, to), whatever their status,
// read with tx.
func CountFpRunsCreatedBetweenTx(tx *gorm.DB, kind, modelKey, triggerKind string, from, to int64) (int64, error) {
	keys := []string{}
	err := tx.Model(&FpRun{}).Where("kind = ? AND model_key = ? AND trigger_kind = ? AND created_at >= ? AND created_at < ?",
		kind, modelKey, triggerKind, from, to).Pluck("model_key", &keys).Error
	if err != nil {
		return 0, err
	}
	var count int64
	for _, key := range keys {
		if key == modelKey {
			count++
		}
	}
	return count, nil
}

// ListLatestFpChannelRunsTx returns the newest channel run of each channel
// of the model, ordered by channel id, read with tx; with diagnosingOnly,
// the newest of those pending or running or started. LayerResults is
// loaded only with withResults.
func ListLatestFpChannelRunsTx(tx *gorm.DB, modelKey string, diagnosingOnly, withResults bool) ([]FpRun, error) {
	var rows []struct {
		Id        int64
		ChannelId int
		ModelKey  string
	}
	latest := tx.Model(&FpRun{}).Where("kind = ? AND model_key = ?", FpRunKindChannel, modelKey)
	if diagnosingOnly {
		latest = latest.Where(fpChannelDiagnosisCondition, fpRunActiveStatuses)
	}
	if err := latest.Select("id", "channel_id", "model_key").Scan(&rows).Error; err != nil {
		return nil, err
	}
	newest := map[int]int64{}
	for _, row := range rows {
		if row.ModelKey == modelKey && row.Id > newest[row.ChannelId] {
			newest[row.ChannelId] = row.Id
		}
	}
	ids := slices.Collect(maps.Values(newest))
	runs := []FpRun{}
	if len(ids) == 0 {
		return runs, nil
	}
	query := tx.Where("id IN ?", ids)
	if !withResults {
		query = query.Omit("layer_results")
	}
	err := query.Order("channel_id, id").Find(&runs).Error
	return runs, err
}

// ListFpRunsOfBaselineTx returns the runs of kind that use the baseline,
// newest first, at most limit rows (limit <= 0 for every row), read with
// tx. LayerResults is not loaded.
func ListFpRunsOfBaselineTx(tx *gorm.DB, kind string, baselineID int64, limit int) ([]FpRun, error) {
	query := tx.Model(&FpRun{}).Where("kind = ? AND baseline_id = ?", kind, baselineID).Omit("layer_results").Order("id DESC")
	if limit > 0 {
		query = query.Limit(limit)
	}
	runs := []FpRun{}
	err := query.Find(&runs).Error
	return runs, err
}

// CountFpScheduledRunsTx counts the e2e runs of the audit target with
// trigger kind scheduled and scheduled_at in [from, to), whatever their
// status, read with tx: the daily plan's idempotency check.
func CountFpScheduledRunsTx(tx *gorm.DB, auditTargetID, from, to int64) (int64, error) {
	var count int64
	err := tx.Model(&FpRun{}).Where("kind = ? AND audit_target_id = ? AND trigger_kind = ? AND scheduled_at >= ? AND scheduled_at < ?",
		FpRunKindE2E, auditTargetID, FpTriggerScheduled, from, to).Count(&count).Error
	return count, err
}

// CountFpSpendingScheduledRunsTx counts the scheduled e2e runs of the audit
// target with scheduled_at in [from, to) that spend or may still spend,
// read with tx: every status except a cancellation before any probe was
// sent. The daily plan counts them against the day's budget.
func CountFpSpendingScheduledRunsTx(tx *gorm.DB, auditTargetID, from, to int64) (int64, error) {
	var count int64
	err := tx.Model(&FpRun{}).Where("kind = ? AND audit_target_id = ? AND trigger_kind = ? AND scheduled_at >= ? AND scheduled_at < ?",
		FpRunKindE2E, auditTargetID, FpTriggerScheduled, from, to).
		Where("(status <> ? OR probes_sent > 0)", FpRunStatusCancelled).Count(&count).Error
	return count, err
}

// ListFpScheduledRunReasonsTx returns the decision_reason of every e2e run
// of the audit target with trigger kind scheduled and scheduled_at in
// [from, to), whatever its status, read with tx: why the runs of an audit
// window ended without an audit.
func ListFpScheduledRunReasonsTx(tx *gorm.DB, auditTargetID, from, to int64) ([]string, error) {
	reasons := []string{}
	err := tx.Model(&FpRun{}).Where("kind = ? AND audit_target_id = ? AND trigger_kind = ? AND scheduled_at >= ? AND scheduled_at < ?",
		FpRunKindE2E, auditTargetID, FpTriggerScheduled, from, to).Order("id").Pluck("decision_reason", &reasons).Error
	return reasons, err
}

// TouchFpRun writes heartbeat_at and progress of a running run, the
// progress being what update makes of the stored one, read and written
// under the run's row lock: a writer that changes the progress under the
// same lock (a confirm trigger joining the run) is never lost. A run that
// is missing or no longer running is left alone, and update is not called.
func TouchFpRun(id, now int64, update func(stored string) (string, error)) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		var runs []FpRun
		if err := lockForUpdate(tx).Select("id", "status", "progress").Where("id = ?", id).Find(&runs).Error; err != nil {
			return err
		}
		if len(runs) == 0 || runs[0].Status != FpRunStatusRunning {
			return nil
		}
		progress, err := update(runs[0].Progress)
		if err != nil {
			return err
		}
		return tx.Model(&FpRun{}).Where("id = ?", id).
			Updates(map[string]any{"heartbeat_at": now, "progress": cleanFpText(progress)}).Error
	})
}

// ListFpRunsByStatus returns the runs of kinds in statuses, oldest first,
// at most limit rows (limit <= 0 for every row). Empty kinds or statuses
// match every value. LayerResults is not loaded.
func ListFpRunsByStatus(kinds, statuses []string, limit int) ([]FpRun, error) {
	query := DB.Model(&FpRun{})
	if len(kinds) > 0 {
		query = query.Where("kind IN ?", kinds)
	}
	if len(statuses) > 0 {
		query = query.Where("status IN ?", statuses)
	}
	if limit > 0 {
		query = query.Limit(limit)
	}
	runs := []FpRun{}
	err := query.Omit("layer_results").Order("id").Find(&runs).Error
	return runs, err
}

// HasActiveFpRuns reports whether a run of kinds is pending or running.
func HasActiveFpRuns(kinds []string) (bool, error) {
	query := DB.Model(&FpRun{}).Where("status IN ?", fpRunActiveStatuses)
	if len(kinds) > 0 {
		query = query.Where("kind IN ?", kinds)
	}
	var ids []int64
	if err := query.Limit(1).Pluck("id", &ids).Error; err != nil {
		return false, err
	}
	return len(ids) > 0, nil
}

// fpDecidedRuns restricts a run query to finished, non-lab runs with a
// result: the runs that count for public state.
func fpDecidedRuns(query *gorm.DB) *gorm.DB {
	return query.Where("status IN ? AND result <> ? AND network_policy <> ?",
		fpRunFinishedStatuses, "", FpNetworkPolicyLab)
}

// ListFpRunsForState returns the decided e2e and confirm runs of exactly
// modelKey on path that finished at or after since, ordered by finished_at
// and id. LayerResults is not loaded; BatchIds is, for the run summaries.
func ListFpRunsForState(modelKey, path string, since int64) ([]FpRun, error) {
	return ListFpRunsForStateTx(DB, modelKey, path, since)
}

// ListFpRunsForStateTx is ListFpRunsForState read with tx (DB or a
// transaction).
func ListFpRunsForStateTx(tx *gorm.DB, modelKey, path string, since int64) ([]FpRun, error) {
	runs := []FpRun{}
	if err := fpDecidedRuns(tx.Model(&FpRun{})).
		Where("model_key = ? AND path = ? AND kind IN ? AND finished_at >= ?",
			modelKey, path, []string{FpRunKindE2E, FpRunKindConfirm}, since).
		Omit("layer_results").Order("finished_at, id").Find(&runs).Error; err != nil {
		return nil, err
	}
	return slices.DeleteFunc(runs, func(r FpRun) bool { return r.ModelKey != modelKey }), nil
}

// GetLatestFpRunForStateTx returns the newest of the runs
// ListFpRunsForStateTx returns without a lower bound (the last by
// finished_at and id), or (nil, nil), read with tx. LayerResults is not
// loaded.
func GetLatestFpRunForStateTx(tx *gorm.DB, modelKey, path string) (*FpRun, error) {
	return fpFirstExactRun(tx, func() *gorm.DB {
		return fpDecidedRuns(tx.Model(&FpRun{})).
			Where("model_key = ? AND path = ? AND kind IN ?", modelKey, path, []string{FpRunKindE2E, FpRunKindConfirm}).
			Order("finished_at DESC, id DESC")
	}, modelKey)
}

// ListFpRunsFinishedBetween returns the decided runs of kinds that finished
// in [from, to), ordered by finished_at and id. LayerResults is not loaded.
func ListFpRunsFinishedBetween(kinds []string, from, to int64) ([]FpRun, error) {
	runs := []FpRun{}
	query := fpDecidedRuns(DB.Model(&FpRun{})).Where("finished_at >= ? AND finished_at < ?", from, to)
	if len(kinds) > 0 {
		query = query.Where("kind IN ?", kinds)
	}
	err := query.Omit("layer_results").Order("finished_at, id").Find(&runs).Error
	return runs, err
}

// ListUnloggedFinishedFpRuns returns finished non-lab runs of the logged
// kinds that sent a probe and have no log entry yet, oldest first: the log
// replay of the maintenance task.
func ListUnloggedFinishedFpRuns(limit int) ([]FpRun, error) {
	query := DB.Where("kind IN ? AND status IN ? AND network_policy <> ? AND probes_sent > 0 AND log_index = ?",
		fpLoggedRunKinds, fpRunFinishedStatuses, FpNetworkPolicyLab, FpLogIndexNone).Order("id")
	if limit > 0 {
		query = query.Limit(limit)
	}
	runs := []FpRun{}
	err := query.Find(&runs).Error
	return runs, err
}

// fpBHRuns restricts a run query to the runs of the daily
// Benjamini–Hochberg pass: decided non-lab e2e and confirm runs with a
// p-value (valid_layers > 0) that hard evidence did not decide.
func fpBHRuns(query *gorm.DB) *gorm.DB {
	return fpDecidedRuns(query).Where("kind IN ? AND valid_layers > 0 AND bh_state <> ?",
		[]string{FpRunKindE2E, FpRunKindConfirm}, FpBHStateHard)
}

// ListFpBHRunsTx returns the runs of the daily Benjamini–Hochberg pass that
// finished in [from, to), ordered by finished_at and id, read with tx. Only
// id, model_key, method_version, p_audit, bh_state and finished_at are
// loaded.
func ListFpBHRunsTx(tx *gorm.DB, from, to int64) ([]FpRun, error) {
	runs := []FpRun{}
	err := fpBHRuns(tx.Model(&FpRun{})).Select("id", "model_key", "method_version", "p_audit", "bh_state", "finished_at").
		Where("finished_at >= ? AND finished_at < ?", from, to).Order("finished_at, id").Find(&runs).Error
	return runs, err
}

// ListFpBHPendingFinishTimes returns the finish times, oldest first, of at
// most limit runs of the daily Benjamini–Hochberg pass that finished before
// before and still have a provisional or empty bh_state: the days whose
// final pass is due.
func ListFpBHPendingFinishTimes(before int64, limit int) ([]int64, error) {
	var times []int64
	err := fpBHRuns(DB.Model(&FpRun{})).
		Where("finished_at < ? AND bh_state IN ?", before,
			[]string{"", FpBHStateProvisionalDiscovery, FpBHStateProvisionalDismissed}).
		Order("finished_at").Limit(limit).Pluck("finished_at", &times).Error
	return times, err
}

// SetFpRunBHStateTx writes the final Benjamini–Hochberg state of a run
// with tx; a run decided by hard evidence keeps "hard". It reports whether
// the row changed.
func SetFpRunBHStateTx(tx *gorm.DB, id int64, state string) (bool, error) {
	result := tx.Model(&FpRun{}).Where("id = ? AND bh_state <> ? AND bh_state <> ?", id, FpBHStateHard, state).
		Update("bh_state", state)
	return result.RowsAffected == 1, result.Error
}

// MarkFpRunMonitoredTx records the monitor step of a run with tx: its
// e-value and monitored_at, once; and bhState, unless the run already has
// a final or hard state (or bhState is ""). It reports false, without an
// error, when the run was already monitored.
func MarkFpRunMonitoredTx(tx *gorm.DB, id, now int64, eValue float64, bhState string) (bool, error) {
	if math.IsNaN(eValue) || math.IsInf(eValue, 0) {
		return false, errors.New("fp_runs.e_value must be a finite number")
	}
	result := tx.Model(&FpRun{}).Where("id = ? AND monitored_at = 0", id).
		Updates(map[string]any{"monitored_at": now, "e_value": eValue})
	if result.Error != nil || result.RowsAffected == 0 {
		return false, result.Error
	}
	if bhState != "" {
		if err := tx.Model(&FpRun{}).Where("id = ? AND bh_state NOT IN ?", id,
			[]string{FpBHStateHard, FpBHStateDiscovery, FpBHStateDismissed}).Update("bh_state", bhState).Error; err != nil {
			return false, err
		}
	}
	return true, nil
}

// ListUnmonitoredFpRuns returns at most limit succeeded non-lab e2e and
// confirm runs with a result whose monitor step has not run, oldest first:
// the post-audit replay of the maintenance task. LayerResults is not
// loaded.
func ListUnmonitoredFpRuns(limit int) ([]FpRun, error) {
	runs := []FpRun{}
	query := DB.Where("kind IN ? AND status = ? AND result <> ? AND network_policy <> ? AND monitored_at = 0",
		[]string{FpRunKindE2E, FpRunKindConfirm}, FpRunStatusSucceeded, "", FpNetworkPolicyLab).Omit("layer_results").Order("id")
	if limit > 0 {
		query = query.Limit(limit)
	}
	err := query.Find(&runs).Error
	return runs, err
}

// ListUnsettledFinishedFpRuns returns the ids of at most limit finished
// runs that are not settled yet, oldest first. An audit run root cancelled
// while it ran is left out until its finalize, which settles it: settled
// before, the ledger would miss the charges the finalize adds and the
// late completions of its requests.
func ListUnsettledFinishedFpRuns(limit int) ([]int64, error) {
	var ids []int64
	query := DB.Model(&FpRun{}).Where("status IN ? AND settled_at = 0", fpRunFinishedStatuses).
		Where("NOT (kind IN ? AND status = ? AND started_at > 0 AND result = ? AND log_index < 0)",
			fpLoggedRunKinds, FpRunStatusCancelled, "").Order("id")
	if limit > 0 {
		query = query.Limit(limit)
	}
	err := query.Pluck("id", &ids).Error
	return ids, err
}

// HasDueFpRuns reports whether a run of kinds is running or pending with
// scheduled_at at or before dueBy.
func HasDueFpRuns(kinds []string, dueBy int64) (bool, error) {
	var ids []int64
	err := DB.Model(&FpRun{}).Where("kind IN ?", kinds).
		Where("status = ? OR (status = ? AND scheduled_at <= ?)", FpRunStatusRunning, FpRunStatusPending, dueBy).
		Limit(1).Pluck("id", &ids).Error
	return len(ids) > 0, err
}

// fpAuditResultKinds are the run kinds whose probe results the retention
// deletes; registration rows (baseline, lineup_pool, framing) are kept.
var fpAuditResultKinds = []string{FpRunKindE2E, FpRunKindConfirm, FpRunKindChannel, FpRunKindDrift}

// DeleteFpAuditProbeResultsFinishedBefore deletes up to limit probe results
// of audit runs (e2e, confirm, channel, drift) that finished before cut, and
// returns how many it deleted. Rows of registration runs, and of a run that
// still waits for its log entry, are kept. The ids are selected first and
// deleted by id list, two statements, because MySQL refuses LIMIT inside an
// IN subquery.
func DeleteFpAuditProbeResultsFinishedBefore(cut int64, limit int) (int64, error) {
	if limit <= 0 {
		return 0, nil
	}
	finishedRuns := DB.Model(&FpRun{}).Select("id").
		Where("kind IN ? AND status IN ? AND finished_at > 0 AND finished_at < ?", fpAuditResultKinds, fpRunFinishedStatuses, cut).
		Where("NOT (kind IN ? AND network_policy <> ? AND probes_sent > 0 AND log_index = ?)",
			fpLoggedRunKinds, FpNetworkPolicyLab, FpLogIndexNone)
	var ids []int64
	if err := DB.Model(&FpProbeResult{}).Where("run_id IN (?)", finishedRuns).
		Order("id").Limit(limit).Pluck("id", &ids).Error; err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	result := DB.Where("id IN ?", ids).Delete(&FpProbeResult{})
	return result.RowsAffected, result.Error
}

// ListFpEvalRuns returns the lab e2e runs of an evaluation of exactly
// modelKey under methodVersion, ordered by id.
func ListFpEvalRuns(modelKey, methodVersion string) ([]FpRun, error) {
	runs := []FpRun{}
	if err := DB.Where("kind = ? AND network_policy = ? AND trigger_kind = ? AND model_key = ? AND method_version = ?",
		FpRunKindE2E, FpNetworkPolicyLab, FpTriggerEval, modelKey, methodVersion).
		Order("id").Find(&runs).Error; err != nil {
		return nil, err
	}
	return slices.DeleteFunc(runs, func(r FpRun) bool { return r.ModelKey != modelKey }), nil
}

// AddFpRunUsage adds d to the run's usage columns in one statement, which is
// atomic on every supported database.
func AddFpRunUsage(tx *gorm.DB, id int64, d FpRunUsageDelta) error {
	if err := requireFiniteFpColumns("fp_runs",
		fpFloatColumn{"cost_estimate", d.CostUsd},
		fpFloatColumn{"ref_cost_usd", d.RefCostUsd}); err != nil {
		return err
	}
	if d == (FpRunUsageDelta{}) {
		return nil
	}
	return tx.Model(&FpRun{}).Where("id = ?", id).Updates(map[string]any{
		"tokens_used":     gorm.Expr("tokens_used + ?", d.Tokens),
		"cost_estimate":   gorm.Expr("cost_estimate + ?", d.CostUsd),
		"ref_tokens_used": gorm.Expr("ref_tokens_used + ?", d.RefTokens),
		"ref_cost_usd":    gorm.Expr("ref_cost_usd + ?", d.RefCostUsd),
		"probes_sent":     gorm.Expr("probes_sent + ?", d.ProbesSent),
	}).Error
}

// LockFpRun returns the run, locked until tx ends, or gorm.ErrRecordNotFound:
// the run row lock of a finalize transaction and of a record update.
func LockFpRun(tx *gorm.DB, id int64) (*FpRun, error) {
	var run FpRun
	if err := lockForUpdate(tx).First(&run, "id = ?", id).Error; err != nil {
		return nil, err
	}
	return &run, nil
}

// ListDuePendingFpRuns returns the pending runs of kinds scheduled at or
// before now, earliest first, at most limit rows (limit <= 0 for every row).
// LayerResults is not loaded.
func ListDuePendingFpRuns(kinds []string, now int64, limit int) ([]FpRun, error) {
	query := DB.Model(&FpRun{}).Where("kind IN ? AND status = ? AND scheduled_at <= ?", kinds, FpRunStatusPending, now).
		Omit("layer_results").Order("scheduled_at, id")
	if limit > 0 {
		query = query.Limit(limit)
	}
	runs := []FpRun{}
	err := query.Find(&runs).Error
	return runs, err
}

// ListFpRunsCancelledWhileRunning returns the runs of kinds that root
// cancelled after they started and that were not finalized yet (no
// result), oldest first, at most limit rows: their finalize still has to
// judge, settle and log what they sent. A settlement by the maintenance
// reconciliation does not finalize a run. LayerResults is not loaded.
func ListFpRunsCancelledWhileRunning(kinds []string, limit int) ([]FpRun, error) {
	query := DB.Model(&FpRun{}).Where("kind IN ? AND status = ? AND started_at > 0 AND result = ?", kinds, FpRunStatusCancelled, "").
		Omit("layer_results").Order("id")
	if limit > 0 {
		query = query.Limit(limit)
	}
	runs := []FpRun{}
	err := query.Find(&runs).Error
	return runs, err
}

// ListFpRunRequestsTx is ListFpRunRequests read with tx.
func ListFpRunRequestsTx(tx *gorm.DB, runID int64) ([]FpRunRequest, error) {
	rows := []FpRunRequest{}
	err := tx.Where("run_id = ?", runID).Order("parent_seq, seq").Find(&rows).Error
	return rows, err
}

// ListFpProbeResultsTx is ListFpProbeResults read with tx.
func ListFpProbeResultsTx(tx *gorm.DB, runID int64, layer, source string) ([]FpProbeResult, error) {
	query := tx.Where("run_id = ?", runID)
	if layer != "" {
		query = query.Where("layer = ?", layer)
	}
	if source != "" {
		query = query.Where("source = ?", source)
	}
	results := []FpProbeResult{}
	err := query.Order("id").Find(&results).Error
	return results, err
}

// RetimeFpRunRequest moves a planned row of a run to dueAt. It reports
// false, without an error, when the row is no longer planned.
func RetimeFpRunRequest(id, dueAt int64) (bool, error) {
	result := DB.Model(&FpRunRequest{}).Where("id = ? AND status = ?", id, FpRunRequestStatusPlanned).
		Update("due_at", dueAt)
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected == 1, nil
}

// SetFpRunRequestResultTx links a completed row to its fp_probe_results row.
func SetFpRunRequestResultTx(tx *gorm.DB, id, resultID int64) error {
	return tx.Model(&FpRunRequest{}).Where("id = ?", id).Update("result_id", resultID).Error
}

// CancelFpRun cancels a pending or running run in its own transaction,
// recording reason as its decision_reason. An audit run (e2e, confirm,
// channel) is cancelled under its model status row lock, the first lock of
// the canonical order, when that row exists; a cancel never creates it, so a
// model that was never audited gets no status row. The run is read without a
// lock to find its model; the conditional update decides whether it is still
// pending or running. It reports false, without an error, when the run is
// missing or already finished.
func CancelFpRun(id int64, reason string) (bool, error) {
	cancelled := false
	err := DB.Transaction(func(tx *gorm.DB) error {
		var runs []FpRun
		if err := tx.Select("id", "kind", "path", "model_key", "status").
			Where("id = ?", id).Limit(1).Find(&runs).Error; err != nil {
			return err
		}
		if len(runs) == 0 || !slices.Contains(fpRunActiveStatuses, runs[0].Status) {
			return nil
		}
		run := runs[0]
		if slices.Contains([]string{FpRunKindE2E, FpRunKindConfirm, FpRunKindChannel}, run.Kind) {
			path := run.Path
			if path == "" {
				path = FpPathE2E
				if run.Kind == FpRunKindChannel {
					path = FpPathChannel
				}
			}
			// Found with a plain read and locked by id: a locking read of a
			// missing row would take a MySQL gap lock.
			var statusIDs []int64
			if err := tx.Model(&FpModelStatus{}).Where("model_key = ? AND path = ?", run.ModelKey, path).
				Limit(1).Pluck("id", &statusIDs).Error; err != nil {
				return err
			}
			if len(statusIDs) == 1 {
				var locked []FpModelStatus
				if err := lockForUpdate(tx).Select("id").Where("id = ?", statusIDs[0]).Find(&locked).Error; err != nil {
					return err
				}
			}
		}
		result := tx.Model(&FpRun{}).
			Where("id = ? AND status IN ?", id, fpRunActiveStatuses).
			Updates(map[string]any{
				"status":          FpRunStatusCancelled,
				"decision_reason": truncateFpColumn(reason, 32),
				"finished_at":     common.GetTimestamp(),
			})
		if result.Error != nil {
			return result.Error
		}
		cancelled = result.RowsAffected == 1
		return nil
	})
	return cancelled, err
}

// CountFpRunsByKindStatus counts runs by kind and status, restricted to
// kinds and statuses (empty for every value).
func CountFpRunsByKindStatus(kinds, statuses []string) (map[string]map[string]int64, error) {
	query := DB.Model(&FpRun{})
	if len(kinds) > 0 {
		query = query.Where("kind IN ?", kinds)
	}
	if len(statuses) > 0 {
		query = query.Where("status IN ?", statuses)
	}
	var rows []struct {
		Kind   string
		Status string
		Total  int64
	}
	if err := query.Select("kind, status, COUNT(*) AS total").Group("kind, status").Scan(&rows).Error; err != nil {
		return nil, err
	}
	counts := map[string]map[string]int64{}
	for _, row := range rows {
		if counts[row.Kind] == nil {
			counts[row.Kind] = map[string]int64{}
		}
		counts[row.Kind][row.Status] = row.Total
	}
	return counts, nil
}

// ---------------------------------------------------------------------------
// Model status
// ---------------------------------------------------------------------------

// LockFpModelStatus returns the status row of the model on path, locked
// until tx ends, creating it first when it does not exist. The row is the
// per-model mutex and the first lock of the canonical order. Where the
// unique index already holds a key that equals modelKey only under the
// database collation (MySQL), modelKey cannot have a row of its own, and
// the lock fails rather than return the other model's row.
func LockFpModelStatus(tx *gorm.DB, modelKey, path string) (*FpModelStatus, error) {
	if modelKey == "" || path == "" {
		return nil, errors.New("fp_model_status: model_key and path are required")
	}
	row := FpModelStatus{ModelKey: modelKey, Path: path, UpdatedAt: common.GetTimestamp()}
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error; err != nil {
		return nil, err
	}
	var status FpModelStatus
	if err := lockForUpdate(tx).Where("model_key = ? AND path = ?", modelKey, path).First(&status).Error; err != nil {
		return nil, err
	}
	if status.ModelKey != modelKey {
		return nil, fmt.Errorf("fp_model_status: model key %q is stored as %q under the database collation", modelKey, status.ModelKey)
	}
	return &status, nil
}

// SaveFpModelStatusTx rewrites every column of the status row except id
// (zero values included) and sets UpdatedAt to now. st must have been read
// with LockFpModelStatus in tx.
func SaveFpModelStatusTx(tx *gorm.DB, st *FpModelStatus) error {
	if st.Id == 0 {
		return errors.New("fp_model_status: saving needs the row id")
	}
	st.UpdatedAt = common.GetTimestamp()
	return tx.Model(st).Select("*").Omit("id").Updates(st).Error
}

// GetFpModelStatus returns the status of exactly modelKey on path without a
// lock, or (nil, nil). The unique index allows one row per key under the
// collation, so one row is read.
func GetFpModelStatus(modelKey, path string) (*FpModelStatus, error) {
	var rows []FpModelStatus
	if err := DB.Where("model_key = ? AND path = ?", modelKey, path).Limit(1).Find(&rows).Error; err != nil {
		return nil, err
	}
	if len(rows) == 0 || rows[0].ModelKey != modelKey {
		return nil, nil
	}
	return &rows[0], nil
}

// ListFpModelStatuses returns every status row ordered by model and path.
func ListFpModelStatuses() ([]FpModelStatus, error) {
	rows := []FpModelStatus{}
	err := DB.Order("model_key, path").Find(&rows).Error
	return rows, err
}

// ListFpModelStatusesE2EPublic returns the e2e status rows with the columns
// the user page reads (never the large admin columns but notes).
func ListFpModelStatusesE2EPublic() ([]FpModelStatus, error) {
	rows := []FpModelStatus{}
	err := DB.Select("id", "model_key", "path", "state", "reason", "since", "review_since", "last_run_at", "runs_7d", "pass_7d",
		"baseline_source", "state_log_index", "notes").
		Where("path = ?", FpPathE2E).Order("model_key").Find(&rows).Error
	return rows, err
}

// ---------------------------------------------------------------------------
// Incidents
// ---------------------------------------------------------------------------

// CreateFpIncidentTx inserts inc with tx, setting OpenedAt when it is 0.
func CreateFpIncidentTx(tx *gorm.DB, inc *FpIncident) error {
	if inc.ModelKey == "" {
		return errors.New("fp_incidents.model_key is required")
	}
	if inc.OpenedAt == 0 {
		inc.OpenedAt = common.GetTimestamp()
	}
	return tx.Create(inc).Error
}

// GetLatestFpIncident returns the newest incident of exactly modelKey, or
// (nil, nil).
func GetLatestFpIncident(modelKey string) (*FpIncident, error) {
	return GetLatestFpIncidentTx(DB, modelKey, false)
}

// GetLatestFpIncidentTx is GetLatestFpIncident with tx; lock keeps the
// model's incident rows locked until tx ends, and reads the returned one
// under the lock.
func GetLatestFpIncidentTx(tx *gorm.DB, modelKey string, lock bool) (*FpIncident, error) {
	query := tx
	if lock {
		query = lockForUpdate(tx)
	}
	ids, err := fpExactModelIDs(query.Model(&FpIncident{}).Where("model_key = ?", modelKey).Order("id DESC"), modelKey)
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	query = tx
	if lock {
		query = lockForUpdate(tx)
	}
	var incident FpIncident
	if err := query.First(&incident, "id = ?", ids[0]).Error; err != nil {
		return nil, err
	}
	return &incident, nil
}

// LockFpIncident returns the incident locked until tx ends, or
// gorm.ErrRecordNotFound.
func LockFpIncident(tx *gorm.DB, id int64) (*FpIncident, error) {
	var incident FpIncident
	if err := lockForUpdate(tx).First(&incident, "id = ?", id).Error; err != nil {
		return nil, err
	}
	return &incident, nil
}

// UpdateFpIncidentTx writes the given columns of an incident with tx.
func UpdateFpIncidentTx(tx *gorm.DB, id int64, fields map[string]any) error {
	if len(fields) == 0 {
		return nil
	}
	columns, err := fpUpdateColumns(&FpIncident{}, fields)
	if err != nil {
		return err
	}
	return tx.Model(&FpIncident{}).Where("id = ?", id).Updates(columns).Error
}

// GetFpIncident returns gorm.ErrRecordNotFound when id does not exist.
func GetFpIncident(id int64) (*FpIncident, error) {
	return GetFpIncidentTx(DB, id)
}

// GetFpIncidentTx is GetFpIncident read with tx (DB or a transaction),
// without a lock.
func GetFpIncidentTx(tx *gorm.DB, id int64) (*FpIncident, error) {
	var incident FpIncident
	if err := tx.First(&incident, "id = ?", id).Error; err != nil {
		return nil, err
	}
	return &incident, nil
}

// AppendFpIncidentActionTx appends action, marshalled to JSON, to the
// incident's actions array under the row lock. Unreadable stored actions are
// an error, never overwritten.
func AppendFpIncidentActionTx(tx *gorm.DB, id int64, action any) error {
	var incident FpIncident
	if err := lockForUpdate(tx).Select("id", "actions").First(&incident, "id = ?", id).Error; err != nil {
		return err
	}
	actions := []common.RawMessage{}
	if stored := strings.TrimSpace(string(incident.Actions)); stored != "" {
		if err := common.UnmarshalJsonStr(stored, &actions); err != nil {
			return fmt.Errorf("fp_incidents.actions of incident %d: %w", id, err)
		}
	}
	encoded, err := common.Marshal(action)
	if err != nil {
		return err
	}
	actions = append(actions, encoded)
	data, err := common.Marshal(actions)
	if err != nil {
		return err
	}
	return tx.Model(&FpIncident{}).Where("id = ?", id).Update("actions", LongText(data)).Error
}

// ResolveFpIncidentTx sets resolved_at once. It reports false, without an
// error, when the incident is missing or already resolved.
func ResolveFpIncidentTx(tx *gorm.DB, id, at int64) (bool, error) {
	result := tx.Model(&FpIncident{}).Where("id = ? AND resolved_at = 0", id).Update("resolved_at", at)
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected == 1, nil
}

// MarkFpIncidentRecoveredTx sets recovered_at once. It reports false,
// without an error, when the incident is missing or already recovered.
func MarkFpIncidentRecoveredTx(tx *gorm.DB, id, at int64) (bool, error) {
	result := tx.Model(&FpIncident{}).Where("id = ? AND recovered_at = 0", id).Update("recovered_at", at)
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected == 1, nil
}

// ListFpIncidents pages through the incidents of exactly modelKey (an empty
// key for every model), newest first, with the total count. Actions is not
// loaded; read one incident with GetFpIncident. num <= 0 returns every row
// from start on.
func ListFpIncidents(modelKey string, start, num int) ([]FpIncident, int64, error) {
	query := DB.Model(&FpIncident{}).Omit("actions").Order("id DESC")
	if modelKey != "" {
		// Filtered and paged here, where the key compares exactly.
		incidents := []FpIncident{}
		if err := query.Where("model_key = ?", modelKey).Find(&incidents).Error; err != nil {
			return nil, 0, err
		}
		incidents = slices.DeleteFunc(incidents, func(i FpIncident) bool { return i.ModelKey != modelKey })
		return pageFpRows(incidents, start, num), int64(len(incidents)), nil
	}
	var total int64
	if err := DB.Model(&FpIncident{}).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	incidents := []FpIncident{}
	err := paginateFp(query, start, num).Find(&incidents).Error
	return incidents, total, err
}

// ---------------------------------------------------------------------------
// Budget days
// ---------------------------------------------------------------------------

// LockFpBudgetDay returns the ledger row of the day and pool, locked until tx
// ends, creating it first when it does not exist.
func LockFpBudgetDay(tx *gorm.DB, dayStart int64, pool string) (*FpBudgetDay, error) {
	if pool == "" {
		return nil, errors.New("fp_budget_days.pool is required")
	}
	row := FpBudgetDay{DayStart: dayStart, Pool: pool, UpdatedAt: common.GetTimestamp()}
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error; err != nil {
		return nil, err
	}
	var day FpBudgetDay
	if err := lockForUpdate(tx).Where("day_start = ? AND pool = ?", dayStart, pool).First(&day).Error; err != nil {
		return nil, err
	}
	return &day, nil
}

// SaveFpBudgetDayTx rewrites every column of the ledger row except id and
// sets UpdatedAt to now. d must have been read with LockFpBudgetDay in tx.
func SaveFpBudgetDayTx(tx *gorm.DB, d *FpBudgetDay) error {
	if d.Id == 0 {
		return errors.New("fp_budget_days: saving needs the row id")
	}
	d.UpdatedAt = common.GetTimestamp()
	return tx.Model(d).Select("*").Omit("id").Updates(d).Error
}

// ListFpBudgetDays returns the ledger rows of the days from from to to,
// both included, ordered by day and pool.
func ListFpBudgetDays(from, to int64) ([]FpBudgetDay, error) {
	return ListFpBudgetDaysTx(DB, from, to)
}

// ListFpBudgetDaysTx is ListFpBudgetDays read with tx (DB or a
// transaction), without a lock.
func ListFpBudgetDaysTx(tx *gorm.DB, from, to int64) ([]FpBudgetDay, error) {
	days := []FpBudgetDay{}
	err := tx.Where("day_start >= ? AND day_start <= ?", from, to).Order("day_start, pool").Find(&days).Error
	return days, err
}

// DeleteFpBudgetDaysBefore deletes the ledger rows of the days that started
// before cut and returns how many it deleted.
func DeleteFpBudgetDaysBefore(cut int64) (int64, error) {
	result := DB.Where("day_start < ?", cut).Delete(&FpBudgetDay{})
	return result.RowsAffected, result.Error
}

// ---------------------------------------------------------------------------
// Admin notices
// ---------------------------------------------------------------------------

// fpAdminNoticeSubject maps a subject longer than the column to "sha256:"
// and its hex SHA-256, so lookups and stored rows use the same key and no
// two subjects collide. A subject with an upper-case letter, a space, a
// control character or a non-ASCII rune takes the same form: MySQL's
// default collations ignore case, accents and trailing spaces, so such a
// subject would share its row with another one there.
func fpAdminNoticeSubject(subject string) string {
	if len(subject) <= fpAdminNoticeSubjectSize && !strings.ContainsFunc(subject, func(r rune) bool {
		return r <= ' ' || r > '~' || ('A' <= r && r <= 'Z')
	}) {
		return subject
	}
	sum := sha256.Sum256([]byte(subject))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// DueFpAdminNotice reports whether a notice of kind about subject may be
// sent at now: none was sent yet, or the last one is at least minInterval
// seconds old.
func DueFpAdminNotice(kind, subject string, now, minInterval int64) (bool, error) {
	var notices []FpAdminNotice
	if err := DB.Where("kind = ? AND subject = ?", kind, fpAdminNoticeSubject(subject)).
		Limit(1).Find(&notices).Error; err != nil {
		return false, err
	}
	if len(notices) == 0 {
		return true, nil
	}
	return notices[0].LastSentAt <= now-minInterval, nil
}

// MarkFpAdminNotice records a sent notice: it inserts the row or updates
// last_sent_at, sent_count and last_detail. Call it only after a send.
func MarkFpAdminNotice(kind, subject string, now int64, detail string) error {
	if kind == "" {
		return errors.New("fp_admin_notices.kind is required")
	}
	subject = fpAdminNoticeSubject(subject)
	detail = cleanFpText(detail)
	// sent_count always changes, so the update's row count tells whether the
	// row exists on every database.
	update := func() (bool, error) {
		result := DB.Model(&FpAdminNotice{}).Where("kind = ? AND subject = ?", kind, subject).
			Updates(map[string]any{
				"last_sent_at": now,
				"sent_count":   gorm.Expr("sent_count + 1"),
				"last_detail":  detail,
			})
		return result.RowsAffected > 0, result.Error
	}
	if updated, err := update(); err != nil || updated {
		return err
	}
	notice := FpAdminNotice{Kind: kind, Subject: subject, LastSentAt: now, SentCount: 1, LastDetail: detail}
	result := DB.Clauses(clause.OnConflict{DoNothing: true}).Create(&notice)
	if result.Error != nil || result.RowsAffected == 1 {
		return result.Error
	}
	// Another node inserted the row in between.
	_, err := update()
	return err
}

// ---------------------------------------------------------------------------
// Audit accounts
// ---------------------------------------------------------------------------

// CreateFpAuditAccount creates the audit user, its token and the account row
// in one transaction. user.Group and the token's fields are set by the
// caller; acc's ids, ActiveGroup, Status, CreatedAt and UserAuthVersion are
// filled here. When acc.AccountGroup already has an active account, the
// refusal is a *common.Message with the key of ErrFpAuditAccountGroupTaken.
func CreateFpAuditAccount(user *User, token *Token, acc *FpAuditAccount) error {
	err := DB.Transaction(func(tx *gorm.DB) error {
		return createFpAuditAccountTx(tx, user, token, acc, common.GetTimestamp())
	})
	return fpAuditAccountCreateError(acc.AccountGroup, 0, err)
}

// RotateFpAuditAccount retires the active account oldID and creates its
// replacement in one transaction, as CreateFpAuditAccount does. It returns
// the old token and user ids, which the caller disables after commit.
func RotateFpAuditAccount(oldID int64, user *User, token *Token, acc *FpAuditAccount, now int64) (oldTokenID, oldUserID int, err error) {
	creating := false
	err = DB.Transaction(func(tx *gorm.DB) error {
		old, err := retireFpAuditAccountTx(tx, oldID, now)
		if err != nil {
			return err
		}
		oldTokenID, oldUserID = old.TokenId, old.UserId
		creating = true
		if err := createFpAuditAccountTx(tx, user, token, acc, now); err != nil {
			return err
		}
		creating = false
		return tx.Model(&FpAuditAccount{}).Where("id = ?", oldID).Update("replaced_by", acc.Id).Error
	})
	if err != nil {
		if creating {
			err = fpAuditAccountCreateError(acc.AccountGroup, oldID, err)
		}
		return 0, 0, err
	}
	return oldTokenID, oldUserID, nil
}

// RetireFpAuditAccount retires the active account id and returns its token
// and user ids, which the caller disables after commit. A missing account
// returns gorm.ErrRecordNotFound; a retired one an error.
func RetireFpAuditAccount(id, now int64) (tokenID, userID int, err error) {
	err = DB.Transaction(func(tx *gorm.DB) error {
		old, err := retireFpAuditAccountTx(tx, id, now)
		if err != nil {
			return err
		}
		tokenID, userID = old.TokenId, old.UserId
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	return tokenID, userID, nil
}

func createFpAuditAccountTx(tx *gorm.DB, user *User, token *Token, acc *FpAuditAccount, now int64) error {
	if acc.AccountGroup == "" {
		return errors.New("fp_audit_accounts.account_group is required")
	}
	taken, err := fpAuditAccountGroupTaken(tx, acc.AccountGroup, 0)
	if err != nil {
		return err
	}
	if taken {
		return fpAuditAccountGroupTakenMessage(acc.AccountGroup)
	}
	if err := user.InsertWithTx(tx, 0); err != nil {
		return err
	}
	token.UserId = user.Id
	if err := tx.Create(token).Error; err != nil {
		return err
	}
	var authVersion int64
	if err := tx.Model(&User{}).Where("id = ?", user.Id).Select("auth_version").Scan(&authVersion).Error; err != nil {
		return err
	}
	activeGroup := fpKeyHash(acc.AccountGroup)
	acc.Id = 0
	acc.UserId = user.Id
	acc.TokenId = token.Id
	acc.ActiveGroup = &activeGroup
	acc.Status = FpAuditAccountStatusActive
	acc.CreatedAt = now
	acc.RetiredAt = 0
	acc.ReplacedBy = 0
	acc.UserAuthVersion = authVersion
	return tx.Create(acc).Error
}

func retireFpAuditAccountTx(tx *gorm.DB, id, now int64) (*FpAuditAccount, error) {
	var old FpAuditAccount
	if err := lockForUpdate(tx).First(&old, "id = ?", id).Error; err != nil {
		return nil, err
	}
	if old.Status != FpAuditAccountStatusActive {
		return nil, fmt.Errorf("fp_audit_accounts: account %d is not active", id)
	}
	if err := tx.Model(&FpAuditAccount{}).Where("id = ?", id).Updates(map[string]any{
		"status":        FpAuditAccountStatusRetired,
		"active_group":  nil,
		"token_key_enc": "",
		"retired_at":    now,
	}).Error; err != nil {
		return nil, err
	}
	return &old, nil
}

// fpAuditAccountGroupTaken reports whether an active account other than
// exceptID (0 for none) holds group.
func fpAuditAccountGroupTaken(tx *gorm.DB, group string, exceptID int64) (bool, error) {
	var ids []int64
	if err := tx.Model(&FpAuditAccount{}).Where("active_group = ? AND id <> ?", fpKeyHash(group), exceptID).
		Limit(1).Pluck("id", &ids).Error; err != nil {
		return false, err
	}
	return len(ids) > 0, nil
}

func fpAuditAccountGroupTakenMessage(group string) error {
	return common.NewMessage(ErrFpAuditAccountGroupTaken.Key, map[string]any{"group": group})
}

// fpAuditAccountCreateError turns a failed create into the group refusal
// when, after the rollback, an account other than retiringID (the account a
// rotation retires, 0 for a plain create) holds the group: a concurrent
// create that passed the pre-check fails on the unique index with the
// driver's error. Any other failure is returned as it is; the rollback
// leaves the account a failed rotation retires active again, so that one is
// never counted.
func fpAuditAccountCreateError(group string, retiringID int64, err error) error {
	if err == nil || group == "" {
		return err
	}
	// A taken account value (ExplainTakenAccountValue) is the unique index too.
	var message *common.Message
	if errors.As(err, &message) && !errors.Is(err, ErrUsernameTaken) && !errors.Is(err, ErrAccountValueTaken) {
		return err
	}
	if taken, checkErr := fpAuditAccountGroupTaken(DB, group, retiringID); checkErr == nil && taken {
		return fpAuditAccountGroupTakenMessage(group)
	}
	return err
}

// GetFpAuditAccount returns gorm.ErrRecordNotFound when id does not exist.
func GetFpAuditAccount(id int64) (*FpAuditAccount, error) {
	var acc FpAuditAccount
	if err := DB.First(&acc, "id = ?", id).Error; err != nil {
		return nil, err
	}
	return &acc, nil
}

// ListFpAuditAccounts returns every account, newest first.
func ListFpAuditAccounts() ([]FpAuditAccount, error) {
	accounts := []FpAuditAccount{}
	err := DB.Order("id DESC").Find(&accounts).Error
	return accounts, err
}

// GetActiveFpAuditAccount returns the active account of group, or
// (nil, nil).
func GetActiveFpAuditAccount(group string) (*FpAuditAccount, error) {
	return GetActiveFpAuditAccountTx(DB, group)
}

// GetActiveFpAuditAccountTx is GetActiveFpAuditAccount read with tx (DB or
// a transaction): a run's start reads it in its own transaction.
func GetActiveFpAuditAccountTx(tx *gorm.DB, group string) (*FpAuditAccount, error) {
	var accounts []FpAuditAccount
	if err := tx.Where("active_group = ?", fpKeyHash(group)).Limit(1).Find(&accounts).Error; err != nil {
		return nil, err
	}
	if len(accounts) == 0 {
		return nil, nil
	}
	return &accounts[0], nil
}

// GetFpAuditAccountBalanceTx returns the quota of an audit account's user
// read with tx, as a run's start reads it in its own transaction; found is
// false when the user row is gone (deleted, or soft-deleted).
func GetFpAuditAccountBalanceTx(tx *gorm.DB, userID int) (quota int, found bool, err error) {
	var quotas []int
	if err := tx.Model(&User{}).Where("id = ?", userID).Limit(1).Pluck("quota", &quotas).Error; err != nil {
		return 0, false, err
	}
	if len(quotas) == 0 {
		return 0, false, nil
	}
	return quotas[0], true, nil
}

// UpdateFpAuditAccountCheck records the last health check of the account.
func UpdateFpAuditAccountCheck(id int64, status string, at int64) error {
	return DB.Model(&FpAuditAccount{}).Where("id = ?", id).Updates(map[string]any{
		"last_check_at":     at,
		"last_check_status": truncateFpColumn(status, 32),
	}).Error
}

// ---------------------------------------------------------------------------
// Passive statistics, alarms and token framings
// ---------------------------------------------------------------------------

// FpPassiveStatKey is the unique key of an fp_passive_stats row.
type FpPassiveStatKey struct {
	BucketHour int64
	NodeId     string
	ChannelId  int
	ModelKey   string
}

// MergeFpPassiveStat adds a delta to the row of key in one transaction: it
// inserts the row with zero counters unless it exists (clause.OnConflict
// DoNothing on idx_fp_passive_stats_key), reads it with lockForUpdate, lets
// apply merge the delta into it in memory, then writes it back. The insert
// comes first, so the locking read always finds the row: of two first
// merges of one key, the second waits for the first one's insert. Locking
// reads of the missing row would take MySQL gap locks, and the two inserts
// would then deadlock. apply runs inside the transaction and must not use
// DB. UpdatedAt is set to now.
func MergeFpPassiveStat(key FpPassiveStatKey, apply func(row *FpPassiveStat) error, now int64) error {
	if key.NodeId == "" || key.ModelKey == "" {
		return errors.New("fp_passive_stats: node_id and model_key are required")
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		empty := FpPassiveStat{BucketHour: key.BucketHour, NodeId: key.NodeId, ChannelId: key.ChannelId, ModelKey: key.ModelKey, UpdatedAt: now}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&empty).Error; err != nil {
			return err
		}
		var row FpPassiveStat
		if err := lockForUpdate(tx).
			Where("bucket_hour = ? AND node_id = ? AND channel_id = ? AND model_key = ?",
				key.BucketHour, key.NodeId, key.ChannelId, key.ModelKey).
			First(&row).Error; err != nil {
			return err
		}
		id := row.Id
		if err := apply(&row); err != nil {
			return err
		}
		row.Id = id
		row.BucketHour, row.NodeId, row.ChannelId, row.ModelKey = key.BucketHour, key.NodeId, key.ChannelId, key.ModelKey
		row.UpdatedAt = now
		// UpdateColumns keeps now: Updates would replace it with the clock.
		return tx.Model(&row).Select("*").Omit("id").UpdateColumns(&row).Error
	})
}

// FpPassiveDailyNode is the node_id of the daily fp_passive_stats rows the
// rollup writes; "@" is not a hostname character, so no node takes it.
const FpPassiveDailyNode = "@daily"

// ListFpPassiveStatsHourly returns up to limit hourly rows (node_id other
// than FpPassiveDailyNode) with bucket_hour in [from, to] and an id above
// afterID, in id order: the detectors read their windows in pages.
func ListFpPassiveStatsHourly(from, to, afterID int64, limit int) ([]FpPassiveStat, error) {
	rows := []FpPassiveStat{}
	query := DB.Where("bucket_hour >= ? AND bucket_hour <= ? AND node_id <> ? AND id > ?", from, to, FpPassiveDailyNode, afterID).Order("id")
	if limit > 0 {
		query = query.Limit(limit)
	}
	err := query.Find(&rows).Error
	return rows, err
}

// ListFpPassiveStatsHourlyBefore returns up to limit hourly rows with
// bucket_hour before cut, oldest first: the rollup's sources.
func ListFpPassiveStatsHourlyBefore(cut int64, limit int) ([]FpPassiveStat, error) {
	rows := []FpPassiveStat{}
	query := DB.Where("bucket_hour < ? AND node_id <> ?", cut, FpPassiveDailyNode).Order("bucket_hour, id")
	if limit > 0 {
		query = query.Limit(limit)
	}
	err := query.Find(&rows).Error
	return rows, err
}

// RollupFpPassiveStats merges the hourly rows ids into the daily row of key
// (node_id FpPassiveDailyNode) in one transaction and returns how many it
// merged: it inserts the daily row with zero counters unless it exists
// (the OnConflict path of MergeFpPassiveStat), reads it with lockForUpdate,
// then reads the hourly rows that still exist with lockForUpdate, lets apply
// merge them into the daily row in memory, writes it back and deletes those
// hourly rows by id. When none of them is left (an earlier rollup took
// them), nothing is written. A crash rolls everything back, so the step can
// be repeated. apply must not use DB.
func RollupFpPassiveStats(key FpPassiveStatKey, ids []int64, apply func(daily *FpPassiveStat, sources []FpPassiveStat) error, now int64) (int64, error) {
	if key.NodeId != FpPassiveDailyNode || key.ModelKey == "" {
		return 0, errors.New("fp_passive_stats: a rollup writes a daily row of a model")
	}
	if len(ids) == 0 {
		return 0, nil
	}
	errNothing := errors.New("fp_passive_stats: nothing to roll up")
	var rolled int64
	err := DB.Transaction(func(tx *gorm.DB) error {
		empty := FpPassiveStat{BucketHour: key.BucketHour, NodeId: key.NodeId, ChannelId: key.ChannelId, ModelKey: key.ModelKey, UpdatedAt: now}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&empty).Error; err != nil {
			return err
		}
		var daily FpPassiveStat
		if err := lockForUpdate(tx).
			Where("bucket_hour = ? AND node_id = ? AND channel_id = ? AND model_key = ?",
				key.BucketHour, key.NodeId, key.ChannelId, key.ModelKey).
			First(&daily).Error; err != nil {
			return err
		}
		var sources []FpPassiveStat
		if err := lockForUpdate(tx).Where("id IN ? AND node_id <> ?", ids, FpPassiveDailyNode).Order("id").Find(&sources).Error; err != nil {
			return err
		}
		if len(sources) == 0 {
			return errNothing
		}
		id := daily.Id
		if err := apply(&daily, sources); err != nil {
			return err
		}
		daily.Id = id
		daily.BucketHour, daily.NodeId, daily.ChannelId, daily.ModelKey = key.BucketHour, key.NodeId, key.ChannelId, key.ModelKey
		daily.UpdatedAt = now
		if err := tx.Model(&daily).Select("*").Omit("id").UpdateColumns(&daily).Error; err != nil {
			return err
		}
		sourceIDs := make([]int64, len(sources))
		for i := range sources {
			sourceIDs[i] = sources[i].Id
		}
		result := tx.Where("id IN ?", sourceIDs).Delete(&FpPassiveStat{})
		rolled = result.RowsAffected
		return result.Error
	})
	if errors.Is(err, errNothing) {
		return 0, nil
	}
	return rolled, err
}

// DeleteFpPassiveDailyStatsBefore deletes up to limit daily rows whose day
// starts before cut and returns how many it deleted. The ids are selected
// first and deleted by id list, two statements, because MySQL refuses LIMIT
// inside an IN subquery.
func DeleteFpPassiveDailyStatsBefore(cut int64, limit int) (int64, error) {
	if limit <= 0 {
		return 0, nil
	}
	var ids []int64
	if err := DB.Model(&FpPassiveStat{}).Where("node_id = ? AND bucket_hour < ?", FpPassiveDailyNode, cut).
		Order("id").Limit(limit).Pluck("id", &ids).Error; err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	result := DB.Where("id IN ?", ids).Delete(&FpPassiveStat{})
	return result.RowsAffected, result.Error
}

// FpPassiveAlarmFilter selects alarms; empty fields match everything, and
// the model key matches exactly.
type FpPassiveAlarmFilter struct {
	ModelKey string
	Detector string
	Action   string
	// Since keeps alarms created at or after it (0 = all).
	Since int64
}

// FpPassiveFlag is a purity flag a passive alarm raises for a model, with
// the creation time of its oldest unexpired alarm.
type FpPassiveFlag struct {
	Name  string `json:"name"`
	Since int64  `json:"since"`
}

// OpenFpPassiveAlarm returns the newest unexpired alarm of the model,
// channel and detector, or (nil, nil).
func OpenFpPassiveAlarm(modelKey string, channelID int, detector string, now int64) (*FpPassiveAlarm, error) {
	var alarms []FpPassiveAlarm
	if err := DB.Where("model_key_hash = ? AND channel_id = ? AND detector = ? AND expires_at > ?",
		fpKeyHash(modelKey), channelID, detector, now).Order("id DESC").Limit(1).Find(&alarms).Error; err != nil {
		return nil, err
	}
	if len(alarms) == 0 {
		return nil, nil
	}
	return &alarms[0], nil
}

// CreateFpPassiveAlarm inserts a, setting CreatedAt and LastSeenAt when they
// are 0.
func CreateFpPassiveAlarm(a *FpPassiveAlarm) error {
	now := common.GetTimestamp()
	if a.CreatedAt == 0 {
		a.CreatedAt = now
	}
	if a.LastSeenAt == 0 {
		a.LastSeenAt = a.CreatedAt
	}
	return DB.Create(a).Error
}

// RefreshFpPassiveAlarm writes the given columns of an open episode
// (last_seen_at, expires_at, statistic, p_value, ...); the model of an
// episode does not change.
func RefreshFpPassiveAlarm(id int64, fields map[string]any) error {
	if len(fields) == 0 {
		return nil
	}
	columns, err := fpUpdateColumns(&FpPassiveAlarm{}, fields)
	if err != nil {
		return err
	}
	for _, column := range []string{"model_key", "model_key_hash"} {
		if _, ok := columns[column]; ok {
			return fmt.Errorf("fp_passive_alarms.%s cannot be updated", column)
		}
	}
	return DB.Model(&FpPassiveAlarm{}).Where("id = ?", id).Updates(columns).Error
}

// SetFpPassiveAlarmAction records how the alarm was handled.
func SetFpPassiveAlarmAction(id int64, action string, confirmRunID int64) error {
	return DB.Model(&FpPassiveAlarm{}).Where("id = ?", id).
		Updates(map[string]any{"action": action, "confirm_run_id": confirmRunID}).Error
}

// CountFpPassiveAlarmsSinceByKeys counts the alarms created at or after
// since per model key among modelKeys (by the exact key hash): one GROUP BY
// per 500 keys. Keys without an alarm are absent.
func CountFpPassiveAlarmsSinceByKeys(modelKeys []string, since int64) (map[string]int, error) {
	out := map[string]int{}
	keyOf := make(map[string]string, len(modelKeys))
	hashes := make([]string, 0, len(modelKeys))
	for _, key := range uniqueFpStrings(modelKeys) {
		hash := fpKeyHash(key)
		keyOf[hash] = key
		hashes = append(hashes, hash)
	}
	for start := 0; start < len(hashes); start += fpEasyChunk {
		var rows []struct {
			ModelKeyHash string
			N            int
		}
		if err := DB.Model(&FpPassiveAlarm{}).Select("model_key_hash, COUNT(*) AS n").
			Where("model_key_hash IN ? AND created_at >= ?", hashes[start:min(start+fpEasyChunk, len(hashes))], since).
			Group("model_key_hash").Scan(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			if key, ok := keyOf[row.ModelKeyHash]; ok {
				out[key] += row.N
			}
		}
	}
	return out, nil
}

// ListFpPassiveAlarms pages through the alarms that match filter, newest
// first, with the total count. num <= 0 returns every row from start on.
func ListFpPassiveAlarms(filter FpPassiveAlarmFilter, start, num int) ([]FpPassiveAlarm, int64, error) {
	query := DB.Model(&FpPassiveAlarm{})
	if filter.ModelKey != "" {
		query = query.Where("model_key_hash = ?", fpKeyHash(filter.ModelKey))
	}
	if filter.Detector != "" {
		query = query.Where("detector = ?", filter.Detector)
	}
	if filter.Action != "" {
		query = query.Where("action = ?", filter.Action)
	}
	if filter.Since > 0 {
		query = query.Where("created_at >= ?", filter.Since)
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	alarms := []FpPassiveAlarm{}
	err := paginateFp(query.Order("id DESC"), start, num).Find(&alarms).Error
	return alarms, total, err
}

// ListActiveFpPassiveFlags returns the flags the model's unexpired alarms
// raise, one per flag name with the oldest creation time, sorted by name.
// They carry no channel id.
func ListActiveFpPassiveFlags(modelKey string, now int64) ([]FpPassiveFlag, error) {
	return ListActiveFpPassiveFlagsTx(DB, modelKey, now)
}

// ListActiveFpPassiveFlagsTx is ListActiveFpPassiveFlags read with tx (DB
// or a transaction).
func ListActiveFpPassiveFlagsTx(tx *gorm.DB, modelKey string, now int64) ([]FpPassiveFlag, error) {
	var rows []struct {
		Flag  string
		Since int64
	}
	if err := tx.Model(&FpPassiveAlarm{}).
		Select("flag, MIN(created_at) AS since").
		Where("model_key_hash = ? AND flag <> ? AND expires_at > ?", fpKeyHash(modelKey), "", now).
		Group("flag").Order("flag").Scan(&rows).Error; err != nil {
		return nil, err
	}
	flags := make([]FpPassiveFlag, 0, len(rows))
	for _, row := range rows {
		flags = append(flags, FpPassiveFlag{Name: row.Flag, Since: row.Since})
	}
	return flags, nil
}

// CountFpPassiveConfirmsSince counts the alarms created at or after since
// that enqueued a confirm audit (a joined confirm adds no spend).
func CountFpPassiveConfirmsSince(since int64) (int64, error) {
	var count int64
	err := DB.Model(&FpPassiveAlarm{}).
		Where("action = ? AND created_at >= ?", FpPassiveActionConfirmEnqueued, since).
		Count(&count).Error
	return count, err
}

// LastFpPassiveConfirm returns the model's newest alarm that enqueued or
// joined a confirm audit, or (nil, nil).
func LastFpPassiveConfirm(modelKey string) (*FpPassiveAlarm, error) {
	var alarms []FpPassiveAlarm
	if err := DB.Where("model_key_hash = ? AND action IN ?", fpKeyHash(modelKey),
		[]string{FpPassiveActionConfirmEnqueued, FpPassiveActionConfirmJoined}).
		Order("created_at DESC, id DESC").Limit(1).Find(&alarms).Error; err != nil {
		return nil, err
	}
	if len(alarms) == 0 {
		return nil, nil
	}
	return &alarms[0], nil
}

// ListUnhandledFpPassiveAlarms returns up to limit unexpired alarms whose
// action is still empty (a task that died between the insert and the
// action), oldest first.
func ListUnhandledFpPassiveAlarms(now int64, limit int) ([]FpPassiveAlarm, error) {
	alarms := []FpPassiveAlarm{}
	query := DB.Where("action = ? AND expires_at > ?", "", now).Order("id")
	if limit > 0 {
		query = query.Limit(limit)
	}
	err := query.Find(&alarms).Error
	return alarms, err
}

// DeleteFpPassiveAlarmsBefore deletes the alarms last seen before cut (dp
// §11.1 step 4) and returns how many it deleted.
func DeleteFpPassiveAlarmsBefore(cut int64) (int64, error) {
	result := DB.Where("last_seen_at < ?", cut).Delete(&FpPassiveAlarm{})
	return result.RowsAffected, result.Error
}

// ActivateFpTokenFraming inserts f as the active framing of its reference
// and marks the reference's previously active framings superseded, in one
// transaction. It sets Status, and CreatedAt when it is 0.
func ActivateFpTokenFraming(f *FpTokenFraming) error {
	f.Status = FpTokenFramingStatusActive
	return DB.Transaction(func(tx *gorm.DB) error { return StoreFpTokenFramingTx(tx, f) })
}

// StoreFpTokenFramingTx inserts f with tx (a transaction), setting CreatedAt
// when it is 0. A framing with status active (or an empty status, which
// becomes active) first marks the reference's active framings superseded,
// read with lockForUpdate; an invalid framing is inserted as it is and
// supersedes nothing. It locks only fp_token_framings rows.
func StoreFpTokenFramingTx(tx *gorm.DB, f *FpTokenFraming) error {
	if f.ReferenceId == 0 {
		return errors.New("fp_token_framings.reference_id is required")
	}
	if f.CreatedAt == 0 {
		f.CreatedAt = common.GetTimestamp()
	}
	if f.Status == "" {
		f.Status = FpTokenFramingStatusActive
	}
	switch f.Status {
	case FpTokenFramingStatusInvalid:
		return tx.Create(f).Error
	case FpTokenFramingStatusActive:
	default:
		return fmt.Errorf("fp_token_framings: a new framing cannot be %s", f.Status)
	}
	var ids []int64
	if err := lockForUpdate(tx).Model(&FpTokenFraming{}).
		Where("reference_id = ? AND status = ?", f.ReferenceId, FpTokenFramingStatusActive).
		Pluck("id", &ids).Error; err != nil {
		return err
	}
	if len(ids) > 0 {
		if err := tx.Model(&FpTokenFraming{}).Where("id IN ?", ids).
			Update("status", FpTokenFramingStatusSuperseded).Error; err != nil {
			return err
		}
	}
	return tx.Create(f).Error
}

// GetActiveFpTokenFraming returns the active framing of the reference, or
// (nil, nil).
func GetActiveFpTokenFraming(referenceID int64) (*FpTokenFraming, error) {
	var framings []FpTokenFraming
	if err := DB.Where("reference_id = ? AND status = ?", referenceID, FpTokenFramingStatusActive).
		Order("id DESC").Limit(1).Find(&framings).Error; err != nil {
		return nil, err
	}
	if len(framings) == 0 {
		return nil, nil
	}
	return &framings[0], nil
}

// ListFpTokenFramings returns the framings of exactly modelKey (an empty
// key for every model), newest first.
func ListFpTokenFramings(modelKey string) ([]FpTokenFraming, error) {
	query := DB.Model(&FpTokenFraming{})
	if modelKey != "" {
		query = query.Where("model_key = ?", modelKey)
	}
	framings := []FpTokenFraming{}
	if err := query.Order("id DESC").Find(&framings).Error; err != nil {
		return nil, err
	}
	// MySQL's default collations also match keys that differ only in case,
	// accents or trailing spaces.
	return slices.DeleteFunc(framings, func(f FpTokenFraming) bool {
		return modelKey != "" && f.ModelKey != modelKey
	}), nil
}

// paginateFp applies an offset and a limit when num is positive.
func paginateFp(query *gorm.DB, start, num int) *gorm.DB {
	if num <= 0 {
		if start > 0 {
			// MySQL accepts OFFSET only together with LIMIT.
			return query.Offset(start).Limit(math.MaxInt32)
		}
		return query
	}
	return query.Offset(max(start, 0)).Limit(num)
}
