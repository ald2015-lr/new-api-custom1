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
	"math"
	"slices"
	"strconv"
	"strings"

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
	// AuditsPerModelPerDay is how many end-to-end audits each model gets.
	AuditsPerModelPerDay int `json:"audits_per_model_per_day"`
	// AlphaAudit is the significance level of one audit; AlphaMonitor that of
	// the e-value monitor; BHQ the false discovery rate of the daily
	// Benjamini-Hochberg pass.
	AlphaAudit   float64 `json:"alpha_audit"`
	AlphaMonitor float64 `json:"alpha_monitor"`
	BHQ          float64 `json:"bh_q"`
	// Daily token budgets of the audited paths and of the reference sources.
	DailyE2ETokenBudget       int `json:"daily_e2e_token_budget"`
	DailyReferenceTokenBudget int `json:"daily_reference_token_budget"`
	// FillerRatio is the number of filler requests sent per probe request.
	FillerRatio float64 `json:"filler_ratio"`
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
}

// defaultFingerprintSetting is never changed after start; normalization
// falls back to it.
var defaultFingerprintSetting = FingerprintSetting{
	Enabled:                      false,
	StrictMode:                   true,
	AuditsPerModelPerDay:         2,
	AlphaAudit:                   0.01,
	AlphaMonitor:                 0.01,
	BHQ:                          0.05,
	DailyE2ETokenBudget:          3_000_000,
	DailyReferenceTokenBudget:    500_000,
	FillerRatio:                  1.0,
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

// The tables below are the single source of the accepted ranges: the option
// validator rejects values outside them, and GetFingerprintSetting replaces a
// stored value outside them (rows loaded from the database skip validation)
// with the default. Every field of FingerprintSetting appears in exactly one
// of them.
var fingerprintBoolOptions = []string{"enabled", "strict_mode", "self_test_enabled"}

// The batch sizes start at the method's minimums: a KBF batch must reach
// the KBF layer's 30 valid first-round answers and an FC batch the FC
// layer's 8 tested questions (method activation checks them again).
var fingerprintIntOptions = map[string]fingerprintIntOption{
	"audits_per_model_per_day":           {1, 48, func(s *FingerprintSetting) *int { return &s.AuditsPerModelPerDay }},
	"daily_e2e_token_budget":             {1, 2_000_000_000, func(s *FingerprintSetting) *int { return &s.DailyE2ETokenBudget }},
	"daily_reference_token_budget":       {1, 2_000_000_000, func(s *FingerprintSetting) *int { return &s.DailyReferenceTokenBudget }},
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
}

var fingerprintFloatOptions = map[string]fingerprintFloatOption{
	"alpha_audit":          {0, 0.5, true, func(s *FingerprintSetting) *float64 { return &s.AlphaAudit }},
	"alpha_monitor":        {0, 0.5, true, func(s *FingerprintSetting) *float64 { return &s.AlphaMonitor }},
	"bh_q":                 {0, 0.5, true, func(s *FingerprintSetting) *float64 { return &s.BHQ }},
	"filler_ratio":         {0, 10, false, func(s *FingerprintSetting) *float64 { return &s.FillerRatio }},
	"passive_sample_rate":  {0, 1, false, func(s *FingerprintSetting) *float64 { return &s.PassiveSampleRate }},
	"registration_max_usd": {0, 10000, true, func(s *FingerprintSetting) *float64 { return &s.RegistrationMaxUSD }},
}

// GetFingerprintSetting returns a snapshot of the settings in which every
// value outside its accepted range is replaced by its default. Changing the
// returned value changes nothing else; settings are saved through the option
// API (model.UpdateOption). It reads under common.OptionMapRWMutex, which the
// option loader holds while it writes the settings, so it must not be called
// by code that already holds that lock.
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
