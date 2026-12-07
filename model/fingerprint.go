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
	"maps"
	"math"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"

	"gorm.io/gorm"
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

// Probe batch statuses, in lifecycle order.
const (
	FpBatchStatusDraft     = "draft"
	FpBatchStatusCommitted = "committed"
	FpBatchStatusActive    = "active"
	FpBatchStatusRetired   = "retired"
	FpBatchStatusRevealed  = "revealed"
)

// FpRunKindBaseline is the kind of a baseline registration run.
const FpRunKindBaseline = "baseline"

// Run statuses.
const (
	FpRunStatusPending   = "pending"
	FpRunStatusRunning   = "running"
	FpRunStatusSucceeded = "succeeded"
	FpRunStatusFailed    = "failed"
	FpRunStatusCancelled = "cancelled"
)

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

// ErrFpReferenceInUse is returned by DeleteFpReference while a baseline or a
// registration run still uses the reference, as its target or as one of its
// discriminators.
var ErrFpReferenceInUse = common.NewMessage("This reference is used by an active baseline or a running registration")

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
	FinishedAt   int64    `json:"finished_at" gorm:"type:bigint;not null;default:0"`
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
}

func (FpRun) TableName() string { return "fp_runs" }

func (r *FpRun) BeforeSave(*gorm.DB) error {
	return requireFiniteFpColumns("fp_runs",
		fpFloatColumn{"p_audit", r.PAudit},
		fpFloatColumn{"cost_estimate", r.CostEstimate})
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

// FpLogEntry is one entry of the transparency log.
type FpLogEntry struct {
	Id            int64    `json:"id" gorm:"primaryKey;autoIncrement"`
	LogIndex      int64    `json:"log_index" gorm:"type:bigint;not null;uniqueIndex:idx_fp_log_entries_log_index"`
	Type          string   `json:"type" gorm:"type:varchar(32);not null;default:''"`
	CanonicalJSON LongText `json:"canonical_json" gorm:"column:canonical_json"`
	LeafHash      string   `json:"leaf_hash" gorm:"type:varchar(64);not null;default:''"`
	CreatedAt     int64    `json:"created_at" gorm:"type:bigint;not null;default:0"`
}

func (FpLogEntry) TableName() string { return "fp_log_entries" }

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

// FpAnchor is an external anchoring receipt of a checkpoint.
type FpAnchor struct {
	Id             int64    `json:"id" gorm:"primaryKey;autoIncrement"`
	CheckpointSize int64    `json:"checkpoint_size" gorm:"type:bigint;not null;default:0;index:idx_fp_anchors_checkpoint"`
	Kind           string   `json:"kind" gorm:"type:varchar(16);not null;default:''"`
	Receipt        LongText `json:"receipt"`
	Status         string   `json:"status" gorm:"type:varchar(16);not null;default:''"`
	ConfirmedAt    int64    `json:"confirmed_at" gorm:"type:bigint;not null;default:0"`
	CreatedAt      int64    `json:"created_at" gorm:"type:bigint;not null;default:0"`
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

// checkFpUpdateFields guards a column map passed to Updates: hooks do not
// see map values, and the id is never rewritten. String values are cleaned
// in place (cleanFpText), since an error text can carry an upstream body.
func checkFpUpdateFields(table string, fields map[string]any) error {
	for column, value := range fields {
		if column == "id" {
			return fmt.Errorf("%s.id cannot be updated", table)
		}
		switch typed := value.(type) {
		case float64:
			if math.IsNaN(typed) || math.IsInf(typed, 0) {
				return fmt.Errorf("%s.%s must be a finite number", table, column)
			}
		case string:
			fields[column] = cleanFpText(typed)
		}
	}
	return nil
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

// GetFpReferenceByModelSource returns (nil, nil) when the model has no
// reference of that source type.
func GetFpReferenceByModelSource(modelKey, sourceType string) (*FpReference, error) {
	var refs []FpReference
	if err := DB.Where("model_key = ? AND source_type = ?", modelKey, sourceType).Limit(1).Find(&refs).Error; err != nil {
		return nil, err
	}
	if len(refs) == 0 {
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
// returns gorm.ErrRecordNotFound. A second reference of the same model and
// source type fails on the unique index with the driver's error; check with
// GetFpReferenceByModelSource first for a clear message.
func SaveFpReference(ref *FpReference) error {
	now := common.GetTimestamp()
	ref.UpdatedAt = now
	if ref.Id == 0 {
		ref.CreatedAt = now
		return DB.Create(ref).Error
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
// baseline, or a pending or running run, refers to it (ErrFpReferenceInUse).
// A registration run refers to its target (reference_id) and to the
// discriminators listed in its progress, which its confirmed plan covers:
// deleting one would make the run impossible to resume. Deleting an id that
// does not exist is not an error. Ids kept in other references'
// DiscriminatorIds are not cleaned up: readers skip missing ids.
func DeleteFpReference(id int64) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		var baselines int64
		if err := tx.Model(&FpBaseline{}).
			Where("reference_id = ? AND status IN ?", id, []string{FpBaselineStatusBuilding, FpBaselineStatusActive}).
			Count(&baselines).Error; err != nil {
			return err
		}
		// Few runs are pending or running at a time; the discriminator ids
		// are inside the progress JSON, which no SQL filters portably.
		var runs []FpRun
		if err := tx.Select("id", "reference_id", "progress").
			Where("status IN ?", []string{FpRunStatusPending, FpRunStatusRunning}).
			Find(&runs).Error; err != nil {
			return err
		}
		if baselines > 0 || slices.ContainsFunc(runs, func(run FpRun) bool { return run.usesReference(id) }) {
			return ErrFpReferenceInUse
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
	var versions []FpMethodVersion
	if err := DB.Where("status = ?", FpMethodStatusActive).Order("id DESC").Limit(1).Find(&versions).Error; err != nil {
		return nil, err
	}
	if len(versions) == 0 {
		return nil, nil
	}
	return &versions[0], nil
}

// GetFpMethodVersion returns the version with the given name, or (nil, nil).
func GetFpMethodVersion(version string) (*FpMethodVersion, error) {
	var versions []FpMethodVersion
	if err := DB.Where("version = ?", version).Limit(1).Find(&versions).Error; err != nil {
		return nil, err
	}
	if len(versions) == 0 {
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
		return tx.Create(v).Error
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
	if err := checkFpUpdateFields("fp_baselines", fields); err != nil {
		return err
	}
	return tx.Model(&FpBaseline{}).Where("id = ?", id).Updates(fields).Error
}

// FailBuildingFpBaseline marks the baseline failed when it is still being
// built; a baseline in any other status is left alone.
func FailBuildingFpBaseline(id int64) error {
	return DB.Model(&FpBaseline{}).Where("id = ? AND status = ?", id, FpBaselineStatusBuilding).
		Update("status", FpBaselineStatusFailed).Error
}

// GetFpBaseline returns gorm.ErrRecordNotFound when id does not exist.
func GetFpBaseline(id int64) (*FpBaseline, error) {
	var baseline FpBaseline
	if err := DB.First(&baseline, "id = ?", id).Error; err != nil {
		return nil, err
	}
	return &baseline, nil
}

// ListFpBaselines pages through the baselines of modelKey (an empty key for
// every model), newest first, with the total count. Data and Calibration are not
// loaded; read one baseline with GetFpBaseline. num <= 0 returns every row
// from start on.
func ListFpBaselines(modelKey string, start, num int) ([]FpBaseline, int64, error) {
	query := DB.Model(&FpBaseline{})
	if modelKey != "" {
		query = query.Where("model_key = ?", modelKey)
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	baselines := []FpBaseline{}
	err := paginateFp(query.Omit("data", "calibration").Order("id DESC"), start, num).Find(&baselines).Error
	return baselines, total, err
}

// GetActiveFpBaseline returns the newest active baseline of the model from
// sourceType (an empty sourceType for any source), or (nil, nil) when there is none.
func GetActiveFpBaseline(modelKey, sourceType string) (*FpBaseline, error) {
	query := DB.Where("model_key = ? AND status = ?", modelKey, FpBaselineStatusActive)
	if sourceType != "" {
		query = query.Where("source_type = ?", sourceType)
	}
	var baselines []FpBaseline
	if err := query.Order("id DESC").Limit(1).Find(&baselines).Error; err != nil {
		return nil, err
	}
	if len(baselines) == 0 {
		return nil, nil
	}
	return &baselines[0], nil
}

// SupersedeFpBaselines marks the active and stale baselines of the model and
// source type superseded, except exceptID. Reserved for phase 2 (stale
// baselines); registration supersedes through ActivateFpBaseline.
func SupersedeFpBaselines(modelKey, sourceType string, exceptID int64) error {
	return supersedeFpBaselines(DB, modelKey, sourceType, exceptID)
}

func supersedeFpBaselines(tx *gorm.DB, modelKey, sourceType string, exceptID int64) error {
	return tx.Model(&FpBaseline{}).
		Where("model_key = ? AND source_type = ? AND id <> ? AND status IN ?",
			modelKey, sourceType, exceptID, []string{FpBaselineStatusActive, FpBaselineStatusStale}).
		Update("status", FpBaselineStatusSuperseded).Error
}

// ActivateFpBaseline writes fields to the baseline, marks it active and
// supersedes the other active and stale baselines of the same model and
// source type, in one transaction. It returns gorm.ErrRecordNotFound when id
// does not exist.
func ActivateFpBaseline(id int64, fields map[string]any) error {
	if err := checkFpUpdateFields("fp_baselines", fields); err != nil {
		return err
	}
	updates := make(map[string]any, len(fields)+1)
	maps.Copy(updates, fields)
	updates["status"] = FpBaselineStatusActive
	return DB.Transaction(func(tx *gorm.DB) error {
		var baseline FpBaseline
		if err := lockForUpdate(tx).Select("id", "model_key", "source_type").First(&baseline, "id = ?", id).Error; err != nil {
			return err
		}
		if err := tx.Model(&FpBaseline{}).Where("id = ?", id).Updates(updates).Error; err != nil {
			return err
		}
		return supersedeFpBaselines(tx, baseline.ModelKey, baseline.SourceType, id)
	})
}

// ---------------------------------------------------------------------------
// Probe batches
// ---------------------------------------------------------------------------

// FpProbeBatchFilter selects batches; empty fields match everything.
type FpProbeBatchFilter struct {
	Layer      string
	ModelKey   string
	Status     string
	BaselineID int64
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
	query := DB.Model(&FpProbeBatch{})
	if filter.Layer != "" {
		query = query.Where("layer = ?", filter.Layer)
	}
	if filter.ModelKey != "" {
		query = query.Where("model_key = ?", filter.ModelKey)
	}
	if filter.Status != "" {
		query = query.Where("status = ?", filter.Status)
	}
	if filter.BaselineID != 0 {
		query = query.Where("baseline_id = ?", filter.BaselineID)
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
// fromStatus, so two nodes cannot both make the same transition. Reserved
// for phase 2 (commit, activation, retirement and reveal of batches).
func UpdateFpProbeBatchStatus(batchID, fromStatus, toStatus string, fields map[string]any) (bool, error) {
	if fromStatus == toStatus {
		return false, fmt.Errorf("fp_probe_batches: status transition %s -> %s does not change the status", fromStatus, toStatus)
	}
	if err := checkFpUpdateFields("fp_probe_batches", fields); err != nil {
		return false, err
	}
	updates := make(map[string]any, len(fields)+1)
	maps.Copy(updates, fields)
	updates["status"] = toStatus
	result := DB.Model(&FpProbeBatch{}).Where("batch_id = ? AND status = ?", batchID, fromStatus).Updates(updates)
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected == 1, nil
}

// ---------------------------------------------------------------------------
// Runs
// ---------------------------------------------------------------------------

// CreateFpRun inserts r, setting CreatedAt when it is 0 and Status to
// pending when it is empty.
func CreateFpRun(r *FpRun) error {
	if r.Status == "" {
		r.Status = FpRunStatusPending
	}
	if r.CreatedAt == 0 {
		r.CreatedAt = common.GetTimestamp()
	}
	return DB.Create(r).Error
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
	if err := checkFpUpdateFields("fp_runs", fields); err != nil {
		return err
	}
	return tx.Model(&FpRun{}).Where("id = ?", id).Updates(fields).Error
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
	var run FpRun
	if err := DB.First(&run, "id = ?", id).Error; err != nil {
		return nil, err
	}
	return &run, nil
}

// ListFpRuns pages through the runs of kind (an empty kind for every
// kind), newest first, with the total count. LayerResults is not loaded; read one run
// with GetFpRun. num <= 0 returns every row from start on.
func ListFpRuns(kind string, start, num int) ([]FpRun, int64, error) {
	query := DB.Model(&FpRun{})
	if kind != "" {
		query = query.Where("kind = ?", kind)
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
