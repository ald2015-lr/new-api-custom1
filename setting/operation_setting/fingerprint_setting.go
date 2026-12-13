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
package operation_setting

import (
	"errors"
	"math"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/config"
)

// FingerprintOptionKeyPrefix starts the option key of every model
// fingerprint audit setting, e.g. "fingerprint_setting.alpha_audit".
const FingerprintOptionKeyPrefix = "fingerprint_setting."

// FingerprintSetting holds the model fingerprint audit settings. None of them
// is a secret: reference keys are stored encrypted in their own table, never
// here, because GET /api/option returns every lowercase key to the console.
type FingerprintSetting struct {
	// Enabled turns the scheduled audits on.
	Enabled bool `json:"enabled"`
	// StrictMode adds the same-history lineup test to each audit.
	StrictMode bool `json:"strict_mode"`
	// AuditsPerModelPerDay is how many end-to-end audits each model gets a
	// day while it is audited every day (AuditIntervalDays 1).
	AuditsPerModelPerDay int `json:"audits_per_model_per_day"`
	// AuditIntervalDays is N: each audit target gets one scheduled audit per
	// window of N UTC days (1: every day, AuditsPerModelPerDay audits). A
	// target may set its own; it takes effect only under a method version
	// with an interval rule.
	AuditIntervalDays int `json:"audit_interval_days"`
	// AlphaAudit is the significance level of one audit; AlphaMonitor that of
	// the e-value monitor; BHQ the false discovery rate of the daily
	// Benjamini-Hochberg pass.
	AlphaAudit   float64 `json:"alpha_audit"`
	AlphaMonitor float64 `json:"alpha_monitor"`
	BHQ          float64 `json:"bh_q"`
	// BudgetUnit is the unit of the daily caps of the audited paths and of
	// the reference sources, per UTC day: "usd" caps the booked USD at
	// DailyE2EUSDBudget and DailyReferenceUSDBudget, with the token budgets
	// as optional second caps (0: none); "tokens" caps tokens only, a token
	// budget of 0 taking the former defaults. Tokens and USD are recorded in
	// both units.
	BudgetUnit                string  `json:"budget_unit"`
	DailyE2EUSDBudget         float64 `json:"daily_e2e_usd_budget"`
	DailyReferenceUSDBudget   float64 `json:"daily_reference_usd_budget"`
	DailyE2ETokenBudget       int     `json:"daily_e2e_token_budget"`
	DailyReferenceTokenBudget int     `json:"daily_reference_token_budget"`
	// FillerRatio is the number of filler requests sent per probe request.
	FillerRatio float64 `json:"filler_ratio"`
	// FillerSource is where fillers come from: "corpus", the active filler
	// corpora, or "none" (no filler and no filler notice).
	FillerSource string `json:"filler_source"`
	// FillerCorpusVersion pins the fillers to one corpus ("filler-" and 12
	// hex digits); "" mixes every active corpus.
	FillerCorpusVersion string `json:"filler_corpus_version"`
	// PassiveSampleRate is the share of real traffic the passive statistics
	// look at.
	PassiveSampleRate float64 `json:"passive_sample_rate"`
	// User self-tests and their rate limits.
	SelfTestEnabled              bool `json:"self_test_enabled"`
	SelfTestPerUserPerHour       int  `json:"self_test_per_user_per_hour"`
	SelfTestPerUserPerDay        int  `json:"self_test_per_user_per_day"`
	SelfTestPerTargetHostPerHour int  `json:"self_test_per_target_host_per_hour"`
	// Probe batch lifecycle: a batch retires after BatchMaxUses audits or
	// BatchMaxDays days, and is revealed RevealDelayDays after it retires.
	BatchMaxUses    int `json:"batch_max_uses"`
	BatchMaxDays    int `json:"batch_max_days"`
	RevealDelayDays int `json:"reveal_delay_days"`
	// Knowledge-boundary (KBF) item bank. KBFItemsPerRequest stays 1 by
	// default because several numbered questions in one request are easy for
	// a router to recognise as a probe.
	KBFItemsPerRequest      int `json:"kbf_items_per_request"`
	KBFBatchSize            int `json:"kbf_batch_size"`
	KBFTargetItems          int `json:"kbf_target_items"`
	KBFStabilityPasses      int `json:"kbf_stability_passes"`
	KBFFreshPasses          int `json:"kbf_fresh_passes"`
	KBFDiscriminatorPasses  int `json:"kbf_discriminator_passes"`
	KBFGenerationPerRequest int `json:"kbf_generation_per_request"`
	KBFMaxGenerationRounds  int `json:"kbf_max_generation_rounds"`
	// Finite-choice (FC) questions and the sample sizes of their
	// distributions: the derivation answers choose each question's categories
	// and test columns and are never counted, the reference answers fill the
	// reference row, the holdout and substitute answers are the honest and
	// substitution pools of the calibration.
	FCQuestionsPerBatch int `json:"fc_questions_per_batch"`
	FCDerivationSamples int `json:"fc_derivation_samples"`
	FCReferenceSamples  int `json:"fc_reference_samples"`
	FCHoldoutSamples    int `json:"fc_holdout_samples"`
	FCSubstituteSamples int `json:"fc_substitute_samples"`
	FCCategoryMinCount  int `json:"fc_category_min_count"`
	FCMaxCategories     int `json:"fc_max_categories"`
	// Simulated audits of the calibration report.
	HonestControlRuns       int `json:"honest_control_runs"`
	SubstitutionControlRuns int `json:"substitution_control_runs"`
	// Baseline registration: spending cap in US dollars, parallel requests,
	// the timeout of one probe or answer request, and the longer timeout of
	// one KBF or FC generation request (a long list that is not streamed).
	RegistrationMaxUSD       float64 `json:"registration_max_usd"`
	RegistrationConcurrency  int     `json:"registration_concurrency"`
	RequestTimeoutSeconds    int     `json:"request_timeout_seconds"`
	GenerationTimeoutSeconds int     `json:"generation_timeout_seconds"`

	// Transparency log: PublicLogEnabled opens the anonymous log endpoints
	// (together with Enabled). The log is anchored in Rekor (LogRekorURL,
	// whose log is LogRekorLogID) and in OpenTimestamps calendars
	// (LogOTSCalendars, a JSON list of https origins); calendar upgrades are
	// fetched only from LogOTSUpgradeHosts (a JSON list of host names), and
	// Bitcoin block headers from LogBTCHeaderSources (a JSON list of https
	// URLs).
	PublicLogEnabled bool `json:"public_log_enabled"`
	// PublicStatusEnabled lets signed-in users read the model status summary
	// (GET /api/fingerprints/models) while Enabled is on; root always can.
	PublicStatusEnabled bool   `json:"public_status_enabled"`
	LogRekorURL         string `json:"log_rekor_url"`
	LogRekorLogID       string `json:"log_rekor_log_id"`
	LogOTSCalendars     string `json:"log_ots_calendars"`
	LogOTSUpgradeHosts  string `json:"log_ots_upgrade_hosts"`
	LogBTCHeaderSources string `json:"log_btc_header_sources"`
	// Probe batch activation: at most BatchActivePerLayer batches of a model
	// and layer are active, and a committed batch is activated only after its
	// commit is anchored when BatchActivateAfterAnchor is set.
	BatchActivePerLayer      int  `json:"batch_active_per_layer"`
	BatchActivateAfterAnchor bool `json:"batch_activate_after_anchor"`
	// End-to-end audits call E2EBaseURL, the site's public API origin (empty:
	// the audits do not run). E2EAllowPrivateResolution lets that host
	// resolve to a private address. E2EClientProfiles is the JSON list of
	// client header profiles (empty: the built-in profiles).
	// E2ELowBalanceQuota is the audit account balance below which root is
	// notified (0: never).
	E2EBaseURL                string `json:"e2e_base_url"`
	E2EAllowPrivateResolution bool   `json:"e2e_allow_private_resolution"`
	E2EClientProfiles         string `json:"e2e_client_profiles"`
	E2ELowBalanceQuota        int    `json:"e2e_low_balance_quota"`
	// Audit scheduling: the send window of a scheduled audit, requests in
	// flight, the deadline of one attempt, and the send window of a confirm
	// audit.
	AuditWindowMinutes         int `json:"audit_window_minutes"`
	AuditConcurrency           int `json:"audit_concurrency"`
	AuditRequestTimeoutSeconds int `json:"audit_request_timeout_seconds"`
	ConfirmWindowMinutes       int `json:"confirm_window_minutes"`
	// Budget admission: the share of the daily budget kept for confirm
	// audits, and the factor applied to a run's expected cost when it is
	// reserved.
	ConfirmReserveShare float64 `json:"confirm_reserve_share"`
	BudgetReserveFactor float64 `json:"budget_reserve_factor"`
	// Reference calls: days between drift checks of a baseline, and the
	// LINEUP pool collected per batch.
	DriftIntervalDays      int `json:"drift_interval_days"`
	LineupSessionsPerBatch int `json:"lineup_sessions_per_batch"`
	LineupBatches          int `json:"lineup_batches"`
	// Channel diagnosis: channels diagnosed per finding (0: off) and
	// diagnoses per model and day.
	ChannelDiagMaxChannels   int `json:"channel_diag_max_channels"`
	ChannelDiagDailyPerModel int `json:"channel_diag_daily_per_model"`
	// Retention in days of probe results and run requests.
	ProbeResultRetentionDays int `json:"probe_result_retention_days"`
	RunRequestRetentionDays  int `json:"run_request_retention_days"`
	// Passive statistics: hourly rows are rolled up into daily rows after
	// PassiveHourlyRetentionDays (never more than PassiveRetentionDays) and
	// deleted after PassiveRetentionDays; at most PassiveConfirmsPerDay
	// confirm audits are enqueued per day from passive alarms, and
	// PassiveChannelDiagnosis lets an alarm start a channel diagnosis.
	PassiveHourlyRetentionDays int  `json:"passive_hourly_retention_days"`
	PassiveRetentionDays       int  `json:"passive_retention_days"`
	PassiveConfirmsPerDay      int  `json:"passive_confirms_per_day"`
	PassiveChannelDiagnosis    bool `json:"passive_channel_diagnosis"`
	// Key-less quick checks, the default audit of every site name (the
	// comparison audit, "deep comparison", is optional per name): while
	// Enabled is on too, QuickCheckEnabled plans the scheduled checks of the
	// site names marked quick_check with probe set QuickCheckSet (lite or
	// standard), as many a day as pool quick allows. Pool quick is capped at
	// QuickCheckDailyUSDBudget whatever BudgetUnit says (per-call prices
	// cannot be expressed in tokens); the checks whose price is unknown or 0
	// (booked at 0 USD) are also capped at QuickCheckDailyTokenBudget tokens
	// (0: 300000). A name is checked on at most QuickCheckMaxChannels channels
	// on the channel path. A quick result counts on the user page for
	// QuickCheckFreshDays days. Rows are kept QuickCheckRetentionDays days,
	// and at least QuickCheckFreshDays + 1 (a result stays valid that long).
	QuickCheckEnabled          bool    `json:"quick_check_enabled"`
	QuickCheckSet              string  `json:"quick_check_set"`
	QuickCheckDailyUSDBudget   float64 `json:"quick_check_daily_usd_budget"`
	QuickCheckDailyTokenBudget int     `json:"quick_check_daily_token_budget"`
	QuickCheckMaxChannels      int     `json:"quick_check_max_channels"`
	QuickCheckFreshDays        int     `json:"quick_check_fresh_days"`
	QuickCheckRetentionDays    int     `json:"quick_check_retention_days"`
}

// defaultFingerprintSetting is never changed after start; normalization
// falls back to it.
var defaultFingerprintSetting = FingerprintSetting{
	Enabled:                      false,
	StrictMode:                   true,
	AuditsPerModelPerDay:         2,
	AuditIntervalDays:            1,
	AlphaAudit:                   0.01,
	AlphaMonitor:                 0.01,
	BHQ:                          0.05,
	BudgetUnit:                   FingerprintBudgetUnitUSD,
	DailyE2EUSDBudget:            5,
	DailyReferenceUSDBudget:      2,
	DailyE2ETokenBudget:          0,
	DailyReferenceTokenBudget:    0,
	FillerRatio:                  DefaultFingerprintFillerRatio,
	FillerSource:                 FingerprintFillerSourceCorpus,
	FillerCorpusVersion:          "",
	PassiveSampleRate:            0.05,
	SelfTestEnabled:              false,
	SelfTestPerUserPerHour:       2,
	SelfTestPerUserPerDay:        6,
	SelfTestPerTargetHostPerHour: 10,
	BatchMaxUses:                 20,
	BatchMaxDays:                 30,
	RevealDelayDays:              7,
	KBFItemsPerRequest:           1,
	KBFBatchSize:                 60,
	KBFTargetItems:               300,
	KBFStabilityPasses:           3,
	KBFFreshPasses:               4,
	KBFDiscriminatorPasses:       2,
	KBFGenerationPerRequest:      40,
	KBFMaxGenerationRounds:       12,
	FCQuestionsPerBatch:          16,
	FCDerivationSamples:          100,
	FCReferenceSamples:           300,
	FCHoldoutSamples:             100,
	FCSubstituteSamples:          100,
	FCCategoryMinCount:           2,
	FCMaxCategories:              20,
	HonestControlRuns:            200,
	SubstitutionControlRuns:      200,
	RegistrationMaxUSD:           20,
	RegistrationConcurrency:      4,
	RequestTimeoutSeconds:        60,
	GenerationTimeoutSeconds:     300,
	PublicLogEnabled:             false,
	PublicStatusEnabled:          false,
	LogRekorURL:                  "https://rekor.sigstore.dev",
	LogRekorLogID:                "c0d23d6ad406973f9559f3ba2d1ca01f84147d8ffc5b8445c224f98b9591801d",
	LogOTSCalendars:              `["https://a.pool.opentimestamps.org","https://a.pool.eternitywall.com","https://ots.btc.catallaxy.com"]`,
	LogOTSUpgradeHosts:           `["alice.btc.calendar.opentimestamps.org","bob.btc.calendar.opentimestamps.org","finney.calendar.eternitywall.com","btc.calendar.catallaxy.com"]`,
	LogBTCHeaderSources:          `["https://blockstream.info/api","https://mempool.space/api"]`,
	BatchActivePerLayer:          3,
	BatchActivateAfterAnchor:     true,
	E2EBaseURL:                   "",
	E2EAllowPrivateResolution:    false,
	E2EClientProfiles:            "",
	E2ELowBalanceQuota:           0,
	AuditWindowMinutes:           180,
	AuditConcurrency:             8,
	AuditRequestTimeoutSeconds:   120,
	ConfirmWindowMinutes:         60,
	ConfirmReserveShare:          0.25,
	BudgetReserveFactor:          1.5,
	DriftIntervalDays:            7,
	LineupSessionsPerBatch:       24,
	LineupBatches:                3,
	ChannelDiagMaxChannels:       5,
	ChannelDiagDailyPerModel:     1,
	ProbeResultRetentionDays:     365,
	RunRequestRetentionDays:      30,
	PassiveHourlyRetentionDays:   14,
	PassiveRetentionDays:         180,
	PassiveConfirmsPerDay:        4,
	PassiveChannelDiagnosis:      false,
	QuickCheckEnabled:            true,
	QuickCheckSet:                FingerprintQuickCheckSetLite,
	QuickCheckDailyUSDBudget:     1,
	QuickCheckDailyTokenBudget:   0,
	QuickCheckMaxChannels:        10,
	QuickCheckFreshDays:          14,
	QuickCheckRetentionDays:      90,
}

var fingerprintSetting = defaultFingerprintSetting

func init() {
	config.GlobalConfig.Register("fingerprint_setting", &fingerprintSetting)
}

// fingerprintIntOption is the accepted range of an integer setting.
type fingerprintIntOption struct {
	min, max int
	field    func(*FingerprintSetting) *int
}

// fingerprintFloatOption is the accepted range of a number setting. The
// lower bound is excluded when minExclusive is set (significance levels and
// the spending cap must be positive).
type fingerprintFloatOption struct {
	min, max     float64
	minExclusive bool
	field        func(*FingerprintSetting) *float64
}

func (o fingerprintFloatOption) allows(value float64) bool {
	if math.IsNaN(value) || math.IsInf(value, 0) || value > o.max {
		return false
	}
	if o.minExclusive {
		return value > o.min
	}
	return value >= o.min
}

// fingerprintStringOption is the validator of a text setting; a nil error
// accepts the value.
type fingerprintStringOption struct {
	validate func(key, value string) error
	field    func(*FingerprintSetting) *string
}

// The tables below are the single source of the accepted ranges: the option
// validator rejects values outside them, and GetFingerprintSetting replaces a
// stored value outside them (rows loaded from the database skip validation)
// with the default. Every field of FingerprintSetting appears in exactly one
// of them.
var fingerprintBoolOptions = []string{
	"enabled", "strict_mode", "self_test_enabled",
	"public_log_enabled", "public_status_enabled", "batch_activate_after_anchor", "e2e_allow_private_resolution", "passive_channel_diagnosis",
	"quick_check_enabled",
}

// The batch sizes start at the method's minimums: a KBF batch must reach
// the KBF layer's 30 valid first-round answers and an FC batch the FC
// layer's 8 tested questions (method activation checks them again).
var fingerprintIntOptions = map[string]fingerprintIntOption{
	"audits_per_model_per_day":           {1, 48, func(s *FingerprintSetting) *int { return &s.AuditsPerModelPerDay }},
	"audit_interval_days":                {1, 30, func(s *FingerprintSetting) *int { return &s.AuditIntervalDays }},
	"daily_e2e_token_budget":             {0, 2_000_000_000, func(s *FingerprintSetting) *int { return &s.DailyE2ETokenBudget }},
	"daily_reference_token_budget":       {0, 2_000_000_000, func(s *FingerprintSetting) *int { return &s.DailyReferenceTokenBudget }},
	"self_test_per_user_per_hour":        {1, 1000, func(s *FingerprintSetting) *int { return &s.SelfTestPerUserPerHour }},
	"self_test_per_user_per_day":         {1, 10000, func(s *FingerprintSetting) *int { return &s.SelfTestPerUserPerDay }},
	"self_test_per_target_host_per_hour": {1, 10000, func(s *FingerprintSetting) *int { return &s.SelfTestPerTargetHostPerHour }},
	"batch_max_uses":                     {1, 1000, func(s *FingerprintSetting) *int { return &s.BatchMaxUses }},
	"batch_max_days":                     {1, 365, func(s *FingerprintSetting) *int { return &s.BatchMaxDays }},
	"reveal_delay_days":                  {1, 365, func(s *FingerprintSetting) *int { return &s.RevealDelayDays }},
	"kbf_items_per_request":              {1, 10, func(s *FingerprintSetting) *int { return &s.KBFItemsPerRequest }},
	"kbf_batch_size":                     {30, 1000, func(s *FingerprintSetting) *int { return &s.KBFBatchSize }},
	"kbf_target_items":                   {1, 5000, func(s *FingerprintSetting) *int { return &s.KBFTargetItems }},
	"kbf_stability_passes":               {1, 10, func(s *FingerprintSetting) *int { return &s.KBFStabilityPasses }},
	"kbf_fresh_passes":                   {1, 20, func(s *FingerprintSetting) *int { return &s.KBFFreshPasses }},
	"kbf_discriminator_passes":           {1, 10, func(s *FingerprintSetting) *int { return &s.KBFDiscriminatorPasses }},
	"kbf_generation_per_request":         {1, 200, func(s *FingerprintSetting) *int { return &s.KBFGenerationPerRequest }},
	"kbf_max_generation_rounds":          {1, 100, func(s *FingerprintSetting) *int { return &s.KBFMaxGenerationRounds }},
	"fc_questions_per_batch":             {8, 100, func(s *FingerprintSetting) *int { return &s.FCQuestionsPerBatch }},
	"fc_derivation_samples":              {1, 5000, func(s *FingerprintSetting) *int { return &s.FCDerivationSamples }},
	"fc_reference_samples":               {1, 5000, func(s *FingerprintSetting) *int { return &s.FCReferenceSamples }},
	"fc_holdout_samples":                 {1, 5000, func(s *FingerprintSetting) *int { return &s.FCHoldoutSamples }},
	"fc_substitute_samples":              {1, 5000, func(s *FingerprintSetting) *int { return &s.FCSubstituteSamples }},
	"fc_category_min_count":              {1, 1000, func(s *FingerprintSetting) *int { return &s.FCCategoryMinCount }},
	"fc_max_categories":                  {1, 100, func(s *FingerprintSetting) *int { return &s.FCMaxCategories }},
	"honest_control_runs":                {1, 10000, func(s *FingerprintSetting) *int { return &s.HonestControlRuns }},
	"substitution_control_runs":          {1, 10000, func(s *FingerprintSetting) *int { return &s.SubstitutionControlRuns }},
	"registration_concurrency":           {1, 32, func(s *FingerprintSetting) *int { return &s.RegistrationConcurrency }},
	"request_timeout_seconds":            {1, 600, func(s *FingerprintSetting) *int { return &s.RequestTimeoutSeconds }},
	"generation_timeout_seconds":         {30, 1800, func(s *FingerprintSetting) *int { return &s.GenerationTimeoutSeconds }},
	"batch_active_per_layer":             {2, 20, func(s *FingerprintSetting) *int { return &s.BatchActivePerLayer }},
	"e2e_low_balance_quota":              {0, common.MaxWalletQuota, func(s *FingerprintSetting) *int { return &s.E2ELowBalanceQuota }},
	"audit_window_minutes":               {30, 1440, func(s *FingerprintSetting) *int { return &s.AuditWindowMinutes }},
	"audit_concurrency":                  {1, 64, func(s *FingerprintSetting) *int { return &s.AuditConcurrency }},
	"audit_request_timeout_seconds":      {30, 600, func(s *FingerprintSetting) *int { return &s.AuditRequestTimeoutSeconds }},
	"confirm_window_minutes":             {10, 240, func(s *FingerprintSetting) *int { return &s.ConfirmWindowMinutes }},
	// Below the method's 14-day maximum baseline age.
	"drift_interval_days":            {1, 13, func(s *FingerprintSetting) *int { return &s.DriftIntervalDays }},
	"channel_diag_max_channels":      {0, 50, func(s *FingerprintSetting) *int { return &s.ChannelDiagMaxChannels }},
	"channel_diag_daily_per_model":   {0, 10, func(s *FingerprintSetting) *int { return &s.ChannelDiagDailyPerModel }},
	"lineup_sessions_per_batch":      {8, 200, func(s *FingerprintSetting) *int { return &s.LineupSessionsPerBatch }},
	"lineup_batches":                 {1, 20, func(s *FingerprintSetting) *int { return &s.LineupBatches }},
	"probe_result_retention_days":    {30, 3650, func(s *FingerprintSetting) *int { return &s.ProbeResultRetentionDays }},
	"run_request_retention_days":     {7, 365, func(s *FingerprintSetting) *int { return &s.RunRequestRetentionDays }},
	"passive_hourly_retention_days":  {9, 90, func(s *FingerprintSetting) *int { return &s.PassiveHourlyRetentionDays }},
	"passive_retention_days":         {30, 3650, func(s *FingerprintSetting) *int { return &s.PassiveRetentionDays }},
	"passive_confirms_per_day":       {0, 48, func(s *FingerprintSetting) *int { return &s.PassiveConfirmsPerDay }},
	"quick_check_daily_token_budget": {0, 100_000_000, func(s *FingerprintSetting) *int { return &s.QuickCheckDailyTokenBudget }},
	"quick_check_max_channels":       {1, 50, func(s *FingerprintSetting) *int { return &s.QuickCheckMaxChannels }},
	"quick_check_fresh_days":         {3, 60, func(s *FingerprintSetting) *int { return &s.QuickCheckFreshDays }},
	"quick_check_retention_days":     {7, 365, func(s *FingerprintSetting) *int { return &s.QuickCheckRetentionDays }},
}

var fingerprintFloatOptions = map[string]fingerprintFloatOption{
	"alpha_audit":           {0, 0.5, true, func(s *FingerprintSetting) *float64 { return &s.AlphaAudit }},
	"alpha_monitor":         {0, 0.5, true, func(s *FingerprintSetting) *float64 { return &s.AlphaMonitor }},
	"bh_q":                  {0, 0.5, true, func(s *FingerprintSetting) *float64 { return &s.BHQ }},
	"filler_ratio":          {0, 10, false, func(s *FingerprintSetting) *float64 { return &s.FillerRatio }},
	"passive_sample_rate":   {0, 1, false, func(s *FingerprintSetting) *float64 { return &s.PassiveSampleRate }},
	"registration_max_usd":  {0, 10000, true, func(s *FingerprintSetting) *float64 { return &s.RegistrationMaxUSD }},
	"confirm_reserve_share": {0, 0.9, false, func(s *FingerprintSetting) *float64 { return &s.ConfirmReserveShare }},
	"budget_reserve_factor": {1, 10, false, func(s *FingerprintSetting) *float64 { return &s.BudgetReserveFactor }},
	// The USD caps are positive: under budget_unit usd they are the caps.
	"daily_e2e_usd_budget":         {0, 100000, true, func(s *FingerprintSetting) *float64 { return &s.DailyE2EUSDBudget }},
	"daily_reference_usd_budget":   {0, 100000, true, func(s *FingerprintSetting) *float64 { return &s.DailyReferenceUSDBudget }},
	"quick_check_daily_usd_budget": {0, 100000, true, func(s *FingerprintSetting) *float64 { return &s.QuickCheckDailyUSDBudget }},
}

var fingerprintStringOptions = map[string]fingerprintStringOption{
	"log_rekor_url": {
		func(key, value string) error {
			return fingerprintOriginError(key, validateFingerprintHTTPSOrigin(value, false))
		},
		func(s *FingerprintSetting) *string { return &s.LogRekorURL },
	},
	"log_rekor_log_id":       {validateFingerprintLogID, func(s *FingerprintSetting) *string { return &s.LogRekorLogID }},
	"log_ots_calendars":      {validateFingerprintOTSCalendars, func(s *FingerprintSetting) *string { return &s.LogOTSCalendars }},
	"log_ots_upgrade_hosts":  {validateFingerprintUpgradeHosts, func(s *FingerprintSetting) *string { return &s.LogOTSUpgradeHosts }},
	"log_btc_header_sources": {validateFingerprintHeaderSources, func(s *FingerprintSetting) *string { return &s.LogBTCHeaderSources }},
	"e2e_base_url": {
		func(key, value string) error {
			return fingerprintOriginError(key, validateFingerprintHTTPSOrigin(value, true))
		},
		func(s *FingerprintSetting) *string { return &s.E2EBaseURL },
	},
	"e2e_client_profiles": {validateFingerprintClientProfiles, func(s *FingerprintSetting) *string { return &s.E2EClientProfiles }},
	"budget_unit": {
		fingerprintEnumOption(FingerprintBudgetUnitUSD, FingerprintBudgetUnitTokens),
		func(s *FingerprintSetting) *string { return &s.BudgetUnit },
	},
	"filler_source": {
		fingerprintEnumOption(FingerprintFillerSourceCorpus, FingerprintFillerSourceNone),
		func(s *FingerprintSetting) *string { return &s.FillerSource },
	},
	"quick_check_set": {
		fingerprintEnumOption(FingerprintQuickCheckSetLite, FingerprintQuickCheckSetStandard),
		func(s *FingerprintSetting) *string { return &s.QuickCheckSet },
	},
	"filler_corpus_version": {
		func(key, value string) error {
			if value == "" || fingerprintFillerCorpusIDPattern.MatchString(value) {
				return nil
			}
			return common.NewMessage("Setting {{key}} must be empty or a filler corpus id", map[string]any{"key": key})
		},
		func(s *FingerprintSetting) *string { return &s.FillerCorpusVersion },
	},
}

// Values of the setting budget_unit.
const (
	FingerprintBudgetUnitUSD    = "usd"
	FingerprintBudgetUnitTokens = "tokens"
)

// Values of the setting quick_check_set: the probe sets of a quick check.
const (
	FingerprintQuickCheckSetLite     = "lite"
	FingerprintQuickCheckSetStandard = "standard"
)

// DefaultFingerprintFillerRatio is the default filler_ratio: one filler per
// four probe requests. The probe_aware evaluation is pre-registered at it.
const DefaultFingerprintFillerRatio = 0.25

// Values of FingerprintSetting.FillerSource.
const (
	FingerprintFillerSourceCorpus = "corpus"
	FingerprintFillerSourceNone   = "none"
)

// fingerprintFillerCorpusIDPattern is the form of a filler corpus id.
var fingerprintFillerCorpusIDPattern = regexp.MustCompile(`^filler-[0-9a-f]{12}$`)

// fingerprintEnumOption is the validator of a text setting that takes one
// of values, compared exactly.
func fingerprintEnumOption(values ...string) func(key, value string) error {
	return func(key, value string) error {
		if slices.Contains(values, value) {
			return nil
		}
		return common.NewMessage("Setting {{key}} must be one of {{values}}", map[string]any{"key": key, "values": strings.Join(values, ", ")})
	}
}

// fingerprintReservedOptions names settings that are refused so that no row
// is stored before their meaning is fixed. They are not fields and nothing
// reads them. Probe disguise (decision 2) and the effort-pin and
// long-context checks (decision 5) are decided: not now. Rotating the audit
// account on a schedule is not decided.
var fingerprintReservedOptions = []string{
	"disguise_enabled", "disguise_version",
	"effort_pin_check_enabled", "effort_pin_checks_per_model_per_day",
	"long_context_check_enabled", "long_context_checks_per_model_per_day", "long_context_input_tokens",
	"audit_account_rotation_days",
}

// fingerprintStringCheck is the validation result of one text setting value.
type fingerprintStringCheck struct {
	value string
	valid bool
}

// fingerprintStringChecks holds, per text setting name, the result for the
// value GetFingerprintSetting saw last, so the JSON lists and URLs are
// parsed again only after the stored value changes.
var fingerprintStringChecks sync.Map

// GetFingerprintSetting returns a snapshot of the settings in which every
// value outside its accepted range is replaced by its default. Changing the
// returned value changes nothing else; settings are saved through the option
// API (model.UpdateOption). It reads under common.OptionMapRWMutex, which the
// option loader holds while it writes the settings, so it must not be called
// by code that already holds that lock. A call copies the settings and
// checks the numeric ranges; a text setting is validated again only when its
// value changed since the last call.
func GetFingerprintSetting() *FingerprintSetting {
	common.OptionMapRWMutex.RLock()
	snapshot := fingerprintSetting
	common.OptionMapRWMutex.RUnlock()

	for _, option := range fingerprintIntOptions {
		value := option.field(&snapshot)
		if *value < option.min || *value > option.max {
			*value = *option.field(&defaultFingerprintSetting)
		}
	}
	for _, option := range fingerprintFloatOptions {
		value := option.field(&snapshot)
		if !option.allows(*value) {
			*value = *option.field(&defaultFingerprintSetting)
		}
	}
	for name, option := range fingerprintStringOptions {
		value := option.field(&snapshot)
		stored, _ := fingerprintStringChecks.Load(name)
		check, cached := stored.(fingerprintStringCheck)
		if !cached || check.value != *value {
			check = fingerprintStringCheck{value: *value, valid: option.validate(FingerprintOptionKeyPrefix+name, *value) == nil}
			fingerprintStringChecks.Store(name, check)
		}
		if !check.valid {
			*value = *option.field(&defaultFingerprintSetting)
		}
	}
	snapshot.LogRekorURL = normalizeFingerprintOrigin(snapshot.LogRekorURL)
	snapshot.E2EBaseURL = normalizeFingerprintOrigin(snapshot.E2EBaseURL)
	snapshot.PassiveHourlyRetentionDays = min(snapshot.PassiveHourlyRetentionDays, snapshot.PassiveRetentionDays)
	return &snapshot
}

// IsFingerprintOptionKey reports whether key belongs to the fingerprint
// audit settings.
func IsFingerprintOptionKey(key string) bool {
	return strings.HasPrefix(key, FingerprintOptionKeyPrefix)
}

// ValidateFingerprintOption checks a fingerprint audit option before it is
// saved. Values are parsed exactly as the settings loader parses them, so an
// accepted value is the value that takes effect. Keys that are not
// fingerprint settings are accepted; unknown keys under the fingerprint
// prefix are rejected so that no row is stored that the settings never read.
func ValidateFingerprintOption(key string, value string) error {
	name, ok := strings.CutPrefix(key, FingerprintOptionKeyPrefix)
	if !ok {
		return nil
	}
	if slices.Contains(fingerprintReservedOptions, name) {
		return common.NewMessage("Setting {{key}} is reserved for a later version", map[string]any{"key": key})
	}
	if option, isString := fingerprintStringOptions[name]; isString {
		return option.validate(key, value)
	}
	if slices.Contains(fingerprintBoolOptions, name) {
		if value != "true" && value != "false" {
			return common.NewMessage("Value must be true or false")
		}
		return nil
	}
	if option, isInt := fingerprintIntOptions[name]; isInt {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed < option.min || parsed > option.max {
			return common.NewMessage("Setting {{key}} must be an integer between {{min}} and {{max}}", map[string]any{
				"key": key, "min": option.min, "max": option.max,
			})
		}
		return nil
	}
	if option, isFloat := fingerprintFloatOptions[name]; isFloat {
		parsed, err := strconv.ParseFloat(value, 64)
		if err == nil && option.allows(parsed) {
			return nil
		}
		params := map[string]any{"key": key, "min": option.min, "max": option.max}
		if option.minExclusive {
			return common.NewMessage("Setting {{key}} must be a number greater than {{min}} and at most {{max}}", params)
		}
		return common.NewMessage("Setting {{key}} must be a number between {{min}} and {{max}}", params)
	}
	return common.NewMessage("Unknown fingerprint setting: {{key}}", map[string]any{"key": key})
}

// fingerprintClientProfile mirrors the client header profile of the
// fingerprint service, which imports this package: Headers holds the header
// list a client sends per protocol ("*" for protocols without their own
// list), in sending order.
type fingerprintClientProfile struct {
	ID      string                               `json:"id"`
	Headers map[string][]fingerprintClientHeader `json:"headers"`
}

type fingerprintClientHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

const (
	fingerprintOTSCalendarsMin       = 3
	fingerprintOTSCalendarsMax       = 8
	fingerprintUpgradeHostsMin       = 1
	fingerprintUpgradeHostsMax       = 16
	fingerprintHeaderSourcesMin      = 2
	fingerprintHeaderSourcesMax      = 6
	fingerprintClientProfilesMax     = 20
	fingerprintClientHeadersMax      = 16
	fingerprintClientHeaderNameSize  = 64
	fingerprintClientHeaderValueSize = 256
)

var fingerprintClientProfileIDPattern = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)

// fingerprintClientProtocols are the protocols new-api serves to its users
// (fingerprint.publicProtocols). A client profile's header lists are named
// after them or "*", the list of every protocol without its own.
var fingerprintClientProtocols = []string{"openai_chat", "openai_responses", "anthropic", "gemini"}

// fingerprintForbiddenClientHeaders are the header names a client profile
// may not set: credentials, hop-by-hop and framing headers, headers that
// name the client's address, and Accept-Encoding (Go's transparent gzip
// stays on). fingerprintForbiddenClientHeaderPrefixes are refused as name
// prefixes.
var (
	fingerprintForbiddenClientHeaders = []string{
		"authorization", "x-api-key", "x-goog-api-key", "api-key", "cookie", "host",
		"content-length", "content-type", "transfer-encoding", "connection", "te", "upgrade",
		"accept-encoding", "forwarded", "x-real-ip",
	}
	fingerprintForbiddenClientHeaderPrefixes = []string{"x-forwarded-", "proxy-", "x-oneapi-"}
)

// ValidateFingerprintE2EBaseURL checks the public API origin of end-to-end
// audits: "" (audits off) or an https origin on port 443 of a DNS host with a
// dot, not an IP literal or localhost, without credentials, path, query or
// fragment.
func ValidateFingerprintE2EBaseURL(value string) error {
	return fingerprintOriginError(FingerprintOptionKeyPrefix+"e2e_base_url", validateFingerprintHTTPSOrigin(value, true))
}

// fingerprintOriginError turns a failed origin check of setting key into its
// console message.
func fingerprintOriginError(key string, err error) error {
	if err == nil {
		return nil
	}
	return common.NewMessage("Setting {{key}} must be an https origin such as https://api.example.com, without path, query or credentials", map[string]any{"key": key})
}

// validateFingerprintHTTPSOrigin accepts an https origin as
// ValidateFingerprintE2EBaseURL describes it (a single trailing "/" is
// allowed), and "" when allowEmpty is set.
func validateFingerprintHTTPSOrigin(value string, allowEmpty bool) error {
	if value == "" {
		if allowEmpty {
			return nil
		}
		return errors.New("the origin is empty")
	}
	parsed, err := parseFingerprintHTTPSURL(value)
	if err != nil {
		return err
	}
	if parsed.Path != "" && parsed.Path != "/" {
		return errors.New("an origin has no path")
	}
	return nil
}

// parseFingerprintHTTPSURL parses an https URL on port 443 of a DNS host,
// without credentials, query or fragment.
func parseFingerprintHTTPSURL(value string) (*url.URL, error) {
	if strings.ContainsFunc(value, func(r rune) bool { return r <= ' ' || r >= 0x7f || r == '\\' }) {
		return nil, errors.New("the URL contains spaces, control or non-ASCII characters")
	}
	parsed, err := url.Parse(value)
	if err != nil {
		return nil, err
	}
	switch {
	case parsed.Scheme != "https":
		return nil, errors.New("the URL is not https")
	case parsed.Opaque != "" || parsed.User != nil:
		return nil, errors.New("the URL has credentials")
	case parsed.RawQuery != "" || parsed.ForceQuery || strings.Contains(value, "#"):
		return nil, errors.New("the URL has a query or fragment")
	case parsed.Port() != "" && parsed.Port() != "443":
		return nil, errors.New("the URL is not on port 443")
	case !validFingerprintDNSHost(parsed.Hostname()):
		return nil, errors.New("the URL host is not a public DNS name")
	}
	return parsed, nil
}

// validFingerprintDNSHost reports whether host is a DNS name with at least
// two labels, not an IP literal, not localhost, and with a top-level label
// that is not all digits.
func validFingerprintDNSHost(host string) bool {
	host = strings.ToLower(host)
	if len(host) == 0 || len(host) > 253 || net.ParseIP(host) != nil {
		return false
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return false
	}
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return false
	}
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
				return false
			}
		}
	}
	return strings.ContainsFunc(labels[len(labels)-1], func(r rune) bool { return r < '0' || r > '9' })
}

// normalizeFingerprintOrigin returns a valid origin in lower case without a
// trailing slash and without the default port 443, so equal origins compare
// equal.
func normalizeFingerprintOrigin(value string) string {
	return strings.TrimSuffix(strings.TrimSuffix(strings.ToLower(value), "/"), ":443")
}

func validateFingerprintLogID(key, value string) error {
	valid := len(value) == 64 && !strings.ContainsFunc(value, func(r rune) bool {
		return (r < '0' || r > '9') && (r < 'a' || r > 'f')
	})
	if !valid {
		return common.NewMessage("Setting {{key}} must be 64 lowercase hexadecimal characters", map[string]any{"key": key})
	}
	return nil
}

func validateFingerprintOTSCalendars(key, value string) error {
	refusal := common.NewMessage("Setting {{key}} must list at least {{min}} https calendars on different hosts", map[string]any{
		"key": key, "min": fingerprintOTSCalendarsMin,
	})
	var calendars []string
	if err := common.UnmarshalJsonStr(value, &calendars); err != nil {
		return refusal
	}
	if len(calendars) < fingerprintOTSCalendarsMin || len(calendars) > fingerprintOTSCalendarsMax {
		return refusal
	}
	hosts := make(map[string]bool, len(calendars))
	for _, calendar := range calendars {
		if validateFingerprintHTTPSOrigin(calendar, false) != nil {
			return refusal
		}
		parsed, _ := url.Parse(calendar)
		host := strings.ToLower(parsed.Hostname())
		if hosts[host] {
			return refusal
		}
		hosts[host] = true
	}
	return nil
}

func validateFingerprintUpgradeHosts(key, value string) error {
	refusal := common.NewMessage("Setting {{key}} must be a JSON list of {{min}} to {{max}} host names", map[string]any{
		"key": key, "min": fingerprintUpgradeHostsMin, "max": fingerprintUpgradeHostsMax,
	})
	var hosts []string
	if err := common.UnmarshalJsonStr(value, &hosts); err != nil {
		return refusal
	}
	if len(hosts) < fingerprintUpgradeHostsMin || len(hosts) > fingerprintUpgradeHostsMax {
		return refusal
	}
	for _, host := range hosts {
		if !validFingerprintDNSHost(host) {
			return refusal
		}
	}
	return nil
}

func validateFingerprintHeaderSources(key, value string) error {
	refusal := common.NewMessage("Setting {{key}} must be a JSON list of https URLs", map[string]any{"key": key})
	var sources []string
	if err := common.UnmarshalJsonStr(value, &sources); err != nil {
		return refusal
	}
	if len(sources) < fingerprintHeaderSourcesMin || len(sources) > fingerprintHeaderSourcesMax {
		return refusal
	}
	for _, source := range sources {
		if _, err := parseFingerprintHTTPSURL(source); err != nil {
			return refusal
		}
	}
	return nil
}

// validateFingerprintClientProfiles accepts "" (the built-in profiles) or a
// JSON list of 1 to 20 profiles with unique ids. Each profile has a header
// list for every protocol in fingerprintClientProtocols, its own or the "*"
// list, and no list for another name: a request of a protocol without a
// list would go out with Go's own User-Agent, and a misspelled list would
// never be sent. Each list has 1 to 16 headers with distinct token names of
// at most 64 bytes and printable ASCII values of at most 256 bytes, sets a
// non-empty User-Agent and no forbidden header.
func validateFingerprintClientProfiles(key, value string) error {
	if value == "" {
		return nil
	}
	refusal := common.NewMessage("Setting {{key}} must be a JSON list of client profiles", map[string]any{"key": key})
	var profiles []fingerprintClientProfile
	if err := common.UnmarshalJsonStr(value, &profiles); err != nil {
		return refusal
	}
	if len(profiles) == 0 || len(profiles) > fingerprintClientProfilesMax {
		return refusal
	}
	ids := make(map[string]bool, len(profiles))
	for _, profile := range profiles {
		if !fingerprintClientProfileIDPattern.MatchString(profile.ID) || ids[profile.ID] || len(profile.Headers) == 0 {
			return refusal
		}
		ids[profile.ID] = true
		for protocol, headers := range profile.Headers {
			if protocol != "*" && !slices.Contains(fingerprintClientProtocols, protocol) {
				return refusal
			}
			if err := validateFingerprintClientHeaders(profile.ID, headers, refusal); err != nil {
				return err
			}
		}
		_, all := profile.Headers["*"]
		if !all && slices.ContainsFunc(fingerprintClientProtocols, func(protocol string) bool {
			_, own := profile.Headers[protocol]
			return !own
		}) {
			return common.NewMessage("Client profile {{id}} must set a User-Agent header", map[string]any{"id": profile.ID})
		}
	}
	return nil
}

func validateFingerprintClientHeaders(profileID string, headers []fingerprintClientHeader, refusal error) error {
	if len(headers) == 0 || len(headers) > fingerprintClientHeadersMax {
		return refusal
	}
	names := make(map[string]bool, len(headers))
	userAgent := false
	for _, header := range headers {
		if !validFingerprintHeaderName(header.Name) || !validFingerprintHeaderValue(header.Value) {
			return refusal
		}
		name := strings.ToLower(header.Name)
		if names[name] {
			return refusal
		}
		names[name] = true
		if slices.Contains(fingerprintForbiddenClientHeaders, name) || slices.ContainsFunc(fingerprintForbiddenClientHeaderPrefixes, func(prefix string) bool {
			return strings.HasPrefix(name, prefix)
		}) {
			return common.NewMessage("Client profile {{id}} sets header {{header}}, which is not allowed", map[string]any{
				"id": profileID, "header": header.Name,
			})
		}
		if name == "user-agent" && header.Value != "" {
			userAgent = true
		}
	}
	if !userAgent {
		return common.NewMessage("Client profile {{id}} must set a User-Agent header", map[string]any{"id": profileID})
	}
	return nil
}

// validFingerprintHeaderName reports whether name is an HTTP token of at
// most 64 bytes.
func validFingerprintHeaderName(name string) bool {
	if len(name) == 0 || len(name) > fingerprintClientHeaderNameSize {
		return false
	}
	for _, r := range name {
		isAlnum := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
		if !isAlnum && !strings.ContainsRune("!#$%&'*+-.^_`|~", r) {
			return false
		}
	}
	return true
}

// validFingerprintHeaderValue reports whether value is printable ASCII of at
// most 256 bytes.
func validFingerprintHeaderValue(value string) bool {
	return len(value) <= fingerprintClientHeaderValueSize &&
		!strings.ContainsFunc(value, func(r rune) bool { return r < ' ' || r > '~' })
}

// OTSCalendars returns the OpenTimestamps calendar origins, in lower case
// without a trailing slash.
func (s *FingerprintSetting) OTSCalendars() []string {
	calendars := fingerprintStringList(s.LogOTSCalendars, defaultFingerprintSetting.LogOTSCalendars, validateFingerprintOTSCalendars)
	for i, calendar := range calendars {
		calendars[i] = normalizeFingerprintOrigin(calendar)
	}
	return calendars
}

// OTSUpgradeHosts returns the host names calendar upgrades may be fetched
// from, in lower case.
func (s *FingerprintSetting) OTSUpgradeHosts() []string {
	hosts := fingerprintStringList(s.LogOTSUpgradeHosts, defaultFingerprintSetting.LogOTSUpgradeHosts, validateFingerprintUpgradeHosts)
	for i, host := range hosts {
		hosts[i] = strings.ToLower(host)
	}
	return hosts
}

// BTCHeaderSources returns the Bitcoin block header source URLs, with the
// host in lower case, without the default port 443 and without a trailing
// slash.
func (s *FingerprintSetting) BTCHeaderSources() []string {
	sources := fingerprintStringList(s.LogBTCHeaderSources, defaultFingerprintSetting.LogBTCHeaderSources, validateFingerprintHeaderSources)
	for i, source := range sources {
		parsed, err := url.Parse(source)
		if err != nil {
			continue
		}
		sources[i] = "https://" + strings.ToLower(parsed.Hostname()) + strings.TrimSuffix(parsed.EscapedPath(), "/")
	}
	return sources
}

// fingerprintStringList parses a JSON list setting, falling back to its
// default when the value does not validate (a FingerprintSetting not read
// through GetFingerprintSetting).
func fingerprintStringList(value, fallback string, validate func(key, value string) error) []string {
	if validate("", value) != nil {
		value = fallback
	}
	var list []string
	if err := common.UnmarshalJsonStr(value, &list); err != nil {
		return nil
	}
	return list
}
