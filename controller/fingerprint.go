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
package controller

import (
	"bytes"
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"reflect"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/fingerprint"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/QuantumNous/new-api/setting/system_setting"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// Admin endpoints of the model fingerprint audit (model_audit permission,
// under /api/fingerprints/admin): reference sources, baseline registration and
// what it produced. No response carries an API key (stored or of a
// channel), the content of a probe batch, or the sealed working state of a
// registration run.

const (
	// fingerprintMaxBodyBytes bounds the JSON body of a request.
	fingerprintMaxBodyBytes = 64 << 10
	// fingerprintMaxModelKeyBytes is the size of the model_key columns.
	fingerprintMaxModelKeyBytes = 128
	// fingerprintMaxDiscriminators bounds the discriminators of a reference:
	// each one adds its own passes to every registration.
	fingerprintMaxDiscriminators = 16
	// fingerprintMaxTokenPriceUSD bounds a reference's price per million
	// tokens; the registration estimate and budget multiply by it.
	fingerprintMaxTokenPriceUSD = 10000
)

// Probe batch layers and run kinds a list may be filtered by.
var (
	fingerprintBatchLayers   = []string{fingerprint.LayerKBF, fingerprint.LayerFC, fingerprint.LayerLineup, fingerprint.LayerDisguise}
	fingerprintBatchStatuses = []string{
		model.FpBatchStatusDraft, model.FpBatchStatusCommitted, model.FpBatchStatusActive,
		model.FpBatchStatusRetired, model.FpBatchStatusRevealed,
	}
)

// errFingerprintRegistrationRunning is returned while a registration task is
// queued or running: only one registration runs at a time.
var errFingerprintRegistrationRunning = common.NewMessage("A fingerprint registration is already running")

// fingerprintReferenceRequest is the body of the create and update
// endpoints. On update, a member left out keeps the stored value; an empty
// api_key keeps the stored key.
type fingerprintReferenceRequest struct {
	ModelKey   string `json:"model_key"`
	SourceType string `json:"source_type"`
	Vendor     string `json:"vendor"`
	// Protocol is empty for the natural protocol of the source.
	Protocol string `json:"protocol"`
	// ChannelId > 0 takes the base URL and the key from that channel.
	ChannelId    int      `json:"channel_id"`
	BaseURL      string   `json:"base_url"`
	APIKey       string   `json:"api_key"`
	ProviderOnly []string `json:"provider_only"`
	// ParamsProfile is a fingerprint.ReferenceProfile, as an object or as
	// JSON text.
	ParamsProfile common.RawMessage `json:"params_profile"`
	// Reasoning picks the default profile when no params_profile is given:
	// on create (default true), and on update to reset the profile.
	Reasoning *bool `json:"reasoning"`
	// UpstreamModel sets the profile's upstream model id ("" clears it)
	// without sending a whole params_profile: on the default profile (on
	// create, or with reasoning) or on the stored one.
	UpstreamModel    *string `json:"upstream_model"`
	PriceInputPerM   float64 `json:"price_input_per_m"`
	PriceOutputPerM  float64 `json:"price_output_per_m"`
	Role             string  `json:"role"`
	DiscriminatorIds []int64 `json:"discriminator_ids"`
	Enabled          *bool   `json:"enabled"`
}

// fingerprintReferenceResponse is a reference as the console sees it: the
// stored key is never returned, only whether there is one.
type fingerprintReferenceResponse struct {
	Id         int64  `json:"id"`
	ModelKey   string `json:"model_key"`
	SourceType string `json:"source_type"`
	Vendor     string `json:"vendor"`
	Protocol   string `json:"protocol"`
	ChannelId  int    `json:"channel_id"`
	BaseURL    string `json:"base_url"`
	HasAPIKey  bool   `json:"has_api_key"`
	// KeySource is where the key comes from: own, channel, vendor (the
	// vendor key of its source) or none.
	KeySource        string                        `json:"key_source"`
	ProviderOnly     []string                      `json:"provider_only"`
	ParamsProfile    *fingerprint.ReferenceProfile `json:"params_profile"`
	PriceInputPerM   float64                       `json:"price_input_per_m"`
	PriceOutputPerM  float64                       `json:"price_output_per_m"`
	Role             string                        `json:"role"`
	DiscriminatorIds []int64                       `json:"discriminator_ids"`
	Enabled          bool                          `json:"enabled"`
	CreatedAt        int64                         `json:"created_at"`
	UpdatedAt        int64                         `json:"updated_at"`
}

// fingerprintPlanRequest is the body of the plan endpoint (it may be empty).
type fingerprintPlanRequest struct {
	Options fingerprint.RegistrationOptions `json:"options"`
}

// fingerprintRegisterRequest confirms a plan by its hash.
type fingerprintRegisterRequest struct {
	PlanHash string                          `json:"plan_hash"`
	Options  fingerprint.RegistrationOptions `json:"options"`
}

// fingerprintRegisterPayload is the payload of a fingerprint_register system
// task. The run reads its confirmed options from fp_runs.progress; the
// copies here only make the task row readable.
type fingerprintRegisterPayload struct {
	ReferenceID int64                           `json:"reference_id"`
	RunID       int64                           `json:"run_id"`
	PlanHash    string                          `json:"plan_hash"`
	Options     fingerprint.RegistrationOptions `json:"options"`
}

// fingerprintRegisterSummary is the result of a fingerprint_register or
// fingerprint_framing task (baseline_id 0 for a run that builds no
// baseline); the details live in fp_runs and fp_baselines.
type fingerprintRegisterSummary struct {
	RunID      int64   `json:"run_id"`
	BaselineID int64   `json:"baseline_id"`
	Status     string  `json:"status"`
	CostUSD    float64 `json:"cost_usd"`
	TokensUsed int64   `json:"tokens_used"`
}

// fingerprintRunResponse is a run without its raw layer results, which for
// a registration hold the sealed working state (secret probe content).
// TriggerKind and TriggerRef say what queued the run (a review re-check
// drift run has trigger_kind review_recheck) and DecisionReason why it
// ended as it did, for example the reason a run was cancelled at its start
// (audit_account_unfunded, baseline_stale, log_not_ready). The detail view
// (model audit console) adds the audit record of an e2e, confirm, channel or drift
// run, the channel runs an e2e or confirm run queued, and the channel id
// and name of a channel run; FpRun.ChannelId itself is never encoded.
type fingerprintRunResponse struct {
	Id             int64                     `json:"id"`
	Kind           string                    `json:"kind"`
	Path           string                    `json:"path"`
	ModelKey       string                    `json:"model_key"`
	ReferenceId    int64                     `json:"reference_id"`
	RunnerId       string                    `json:"runner_id"`
	TargetHost     string                    `json:"target_host"`
	UserId         int                       `json:"user_id"`
	MethodVersion  string                    `json:"method_version"`
	BaselineId     int64                     `json:"baseline_id"`
	BatchIds       common.RawMessage         `json:"batch_ids"`
	AuditTargetId  int64                     `json:"audit_target_id"`
	TriggerKind    string                    `json:"trigger_kind"`
	TriggerRef     string                    `json:"trigger_ref"`
	ConfirmOf      int64                     `json:"confirm_of"`
	CreatedAt      int64                     `json:"created_at"`
	ScheduledAt    int64                     `json:"scheduled_at"`
	StartedAt      int64                     `json:"started_at"`
	FinishedAt     int64                     `json:"finished_at"`
	Status         string                    `json:"status"`
	Result         string                    `json:"result"`
	DecisionReason string                    `json:"decision_reason"`
	PAudit         float64                   `json:"p_audit"`
	PurityFlags    common.RawMessage         `json:"purity_flags"`
	Attribution    common.RawMessage         `json:"attribution"`
	MixEstimate    common.RawMessage         `json:"mix_estimate"`
	ProbesSent     int                       `json:"probes_sent"`
	TokensUsed     int64                     `json:"tokens_used"`
	CostEstimate   float64                   `json:"cost_estimate"`
	Progress       common.RawMessage         `json:"progress"`
	Error          string                    `json:"error"`
	LogIndex       int64                     `json:"log_index"`
	Task           *model.SystemTaskResponse `json:"task,omitempty"`
	// Set by GetFingerprintRun only.
	Audit       *fingerprint.AuditRecord       `json:"audit,omitempty"`        // kinds e2e, confirm, channel, drift
	ChannelRuns []fingerprint.ChannelDiagnosis `json:"channel_runs,omitempty"` // kinds e2e, confirm
	ChannelId   int                            `json:"channel_id,omitempty"`   // kind channel
	ChannelName string                         `json:"channel_name,omitempty"` // kind channel
}

// fingerprintBaselineResponse is a baseline; Data and Calibration are set
// on the detail endpoint only.
type fingerprintBaselineResponse struct {
	Id                int64                          `json:"id"`
	ReferenceId       int64                          `json:"reference_id"`
	ModelKey          string                         `json:"model_key"`
	SourceType        string                         `json:"source_type"`
	MethodVersion     string                         `json:"method_version"`
	CapturedAt        int64                          `json:"captured_at"`
	SampleCount       int                            `json:"sample_count"`
	Status            string                         `json:"status"`
	RegistrationRunId int64                          `json:"registration_run_id"`
	CreatedAt         int64                          `json:"created_at"`
	LogIndex          int64                          `json:"log_index"`
	Data              *fingerprint.BaselineData      `json:"data,omitempty"`
	Calibration       *fingerprint.CalibrationReport `json:"calibration,omitempty"`
}

// fingerprintMethodResponse is a method version with its definition.
type fingerprintMethodResponse struct {
	Id          int64             `json:"id"`
	Version     string            `json:"version"`
	SuiteHash   string            `json:"suite_hash"`
	Status      string            `json:"status"`
	ActivatedAt int64             `json:"activated_at"`
	CreatedAt   int64             `json:"created_at"`
	LogIndex    int64             `json:"log_index"`
	Thresholds  common.RawMessage `json:"thresholds"`
	Definition  common.RawMessage `json:"definition"`
}

// fingerprintEvalResponse is one evaluation scenario of a baseline.
type fingerprintEvalResponse struct {
	Id            int64             `json:"id"`
	MethodVersion string            `json:"method_version"`
	BaselineId    int64             `json:"baseline_id"`
	Scenario      string            `json:"scenario"`
	N             int               `json:"n"`
	Detections    int               `json:"detections"`
	CiLo          float64           `json:"ci_lo"`
	CiHi          float64           `json:"ci_hi"`
	FprValues     common.RawMessage `json:"fpr_values"`
	Detail        common.RawMessage `json:"detail"`
	CreatedAt     int64             `json:"created_at"`
	LogIndex      int64             `json:"log_index"`
}

// ---------------------------------------------------------------------------
// References
// ---------------------------------------------------------------------------

// ListFingerprintReferences lists every reference source.
func ListFingerprintReferences(c *gin.Context) {
	refs, err := model.ListFpReferences()
	if err != nil {
		common.ApiError(c, err)
		return
	}
	stored, err := fingerprint.StoredVendorKeySources()
	if err != nil {
		common.ApiError(c, err)
		return
	}
	items := make([]fingerprintReferenceResponse, len(refs))
	for i := range refs {
		items[i] = fingerprintReferenceView(&refs[i], stored)
	}
	common.ApiSuccess(c, items)
}

// CreateFingerprintReference adds a reference source.
func CreateFingerprintReference(c *gin.Context) {
	saveFingerprintReference(c, nil)
}

// UpdateFingerprintReference changes a reference source; the members the
// body leaves out keep their values. A registration confirmed with the
// reference (as target or discriminator) covers its row in the plan hash,
// so after a change that registration cannot be resumed and is planned
// again.
func UpdateFingerprintReference(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	ref, ok := loadFingerprintReference(c, id)
	if !ok {
		return
	}
	saveFingerprintReference(c, ref)
}

// saveFingerprintReference validates the request body against existing (nil
// to create a reference) and saves the result. A reference either calls its
// source directly, with its own key sealed with the fingerprint data key, or
// borrows the key and base URL of a channel of the source's type; both are
// checked as the registration will use them (fingerprint.ValidateDirectConfig).
func saveFingerprintReference(c *gin.Context, existing *model.FpReference) {
	var req fingerprintReferenceRequest
	present, err := decodeFingerprintRequest(c, &req)
	if err != nil {
		common.ApiErrorT(c, "Invalid request parameters: {{error}}", map[string]any{"error": err.Error()})
		return
	}
	creating := existing == nil
	ref := &model.FpReference{Role: model.FpReferenceRoleReference, Enabled: true}
	if !creating {
		copied := *existing
		ref = &copied
	}

	// The model and its source identify the baselines of a reference.
	modelKey := strings.TrimSpace(req.ModelKey)
	sourceType := strings.TrimSpace(req.SourceType)
	vendor := strings.TrimSpace(req.Vendor)
	if creating {
		ref.ModelKey, ref.SourceType, ref.Vendor = modelKey, sourceType, vendor
	} else if (present["model_key"] && modelKey != ref.ModelKey) ||
		(present["source_type"] && sourceType != ref.SourceType) ||
		(present["vendor"] && vendor != ref.Vendor) {
		common.ApiErrorT(c, "The model, source type and vendor of a reference cannot be changed; create a new reference instead")
		return
	}
	if !fingerprintModelKeyValid(ref.ModelKey) {
		common.ApiErrorT(c, "Model name {{model}} is invalid", map[string]any{"model": ref.ModelKey})
		return
	}
	if ref.SourceType != fingerprint.SourceTypeOfficial && ref.SourceType != fingerprint.SourceTypeOpenRouter {
		common.ApiErrorT(c, "Source type must be official or openrouter")
		return
	}
	if fingerprint.DefaultProviderOnly(ref.Vendor) == nil {
		common.ApiErrorT(c, "Vendor must be openai, anthropic or google")
		return
	}

	if present["protocol"] {
		ref.Protocol = strings.TrimSpace(req.Protocol)
	}
	protocol, err := fingerprint.ReferenceProtocol(ref)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	ref.Protocol = string(protocol)

	if present["price_input_per_m"] {
		ref.PriceInputPerM = req.PriceInputPerM
	}
	if present["price_output_per_m"] {
		ref.PriceOutputPerM = req.PriceOutputPerM
	}
	if err := checkFingerprintReferencePrices(ref); err != nil {
		common.ApiError(c, err)
		return
	}

	if present["role"] {
		ref.Role = strings.TrimSpace(req.Role)
	}
	if ref.Role != model.FpReferenceRoleReference && ref.Role != model.FpReferenceRoleDiscriminator {
		common.ApiErrorT(c, "Role must be reference or discriminator")
		return
	}
	if req.Enabled != nil {
		ref.Enabled = *req.Enabled
	}

	// The parameter profile: an explicit one (an object, or its JSON text)
	// wins; otherwise a new reference, or one whose reasoning flag is given,
	// gets the default of its source. An upstream model sent alone is set on
	// that default or on the stored profile.
	var profile *fingerprint.ReferenceProfile
	text := common.JsonRawMessageToString(req.ParamsProfile)
	switch {
	case text != "" && req.UpstreamModel != nil:
		common.ApiErrorT(c, "upstream_model cannot be sent together with params_profile")
		return
	case text != "":
		parsed, err := fingerprint.ParseReferenceProfile(text)
		if err != nil {
			common.ApiError(c, err)
			return
		}
		profile = &parsed
	case creating || req.Reasoning != nil:
		defaults := fingerprint.DefaultReferenceProfile(ref.Vendor, ref.SourceType, req.Reasoning == nil || *req.Reasoning)
		profile = &defaults
	case req.UpstreamModel != nil:
		stored, err := fingerprint.ReferenceProfileOf(ref)
		if err != nil {
			common.ApiError(c, err)
			return
		}
		profile = &stored
	}
	if req.UpstreamModel != nil {
		profile.UpstreamModel = strings.TrimSpace(*req.UpstreamModel)
		if err := profile.Validate(); err != nil {
			common.ApiError(c, err)
			return
		}
	}
	if profile != nil {
		text, err := common.Marshal(profile)
		if err != nil {
			common.ApiError(c, err)
			return
		}
		ref.ParamsProfile = string(text)
	}

	if present["discriminator_ids"] || creating {
		ids, err := fingerprintDiscriminatorIDs(ref.Id, req.DiscriminatorIds)
		if err != nil {
			common.ApiError(c, err)
			return
		}
		if err := ref.SetDiscriminatorIDs(ids); err != nil {
			common.ApiError(c, err)
			return
		}
	}

	// An OpenRouter source pins the vendor's first-party provider; an
	// official source pins none.
	var providers []string
	if present["provider_only"] {
		for _, provider := range req.ProviderOnly {
			if provider = strings.TrimSpace(provider); provider != "" {
				providers = append(providers, provider)
			}
		}
	} else if stored, err := ref.GetProviderOnly(); err == nil {
		// A stored list that cannot be read is replaced like a missing one.
		providers = stored
	}
	if len(providers) == 0 && ref.SourceType == fingerprint.SourceTypeOpenRouter {
		providers = fingerprint.DefaultProviderOnly(ref.Vendor)
	}
	if err := ref.SetProviderOnly(providers); err != nil {
		common.ApiError(c, err)
		return
	}

	apiKey := strings.TrimSpace(req.APIKey)
	baseURL := strings.TrimSpace(req.BaseURL)
	if present["channel_id"] {
		ref.ChannelId = req.ChannelId
	}
	if ref.ChannelId != 0 && (apiKey != "" || (present["base_url"] && baseURL != "")) {
		common.ApiErrorT(c, "A reference that uses a channel takes its base URL and API key from the channel")
		return
	}
	if ref.ChannelId == 0 && present["base_url"] {
		ref.BaseURL = baseURL
	}
	if err := checkFingerprintReferenceSource(ref, apiKey, providers); err != nil {
		common.ApiError(c, err)
		return
	}

	if creating {
		duplicate, err := model.GetFpReferenceByModelSource(ref.ModelKey, ref.SourceType)
		if err != nil {
			common.ApiError(c, err)
			return
		}
		if duplicate != nil {
			common.ApiErrorT(c, "A reference for model {{model}} from source {{source}} already exists",
				map[string]any{"model": ref.ModelKey, "source": ref.SourceType})
			return
		}
	}
	if err := model.SaveFpReference(ref); err != nil {
		common.ApiError(c, err)
		return
	}
	fingerprint.InvalidateConsoleCaches()
	stored, err := fingerprint.StoredVendorKeySources()
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccessT(c, "Saved successfully", fingerprintReferenceView(ref, stored))
}

// fingerprintModelKeyValid reports whether key can be a model key: 1 to 128
// bytes without spaces or control characters.
func fingerprintModelKeyValid(key string) bool {
	return key != "" && len(key) <= fingerprintMaxModelKeyBytes &&
		!strings.ContainsFunc(key, func(r rune) bool { return r <= ' ' || r == 0x7f })
}

// checkFingerprintReferencePrices refuses list prices outside 0 to
// fingerprintMaxTokenPriceUSD per million tokens (NaN included).
func checkFingerprintReferencePrices(ref *model.FpReference) error {
	if !(ref.PriceInputPerM >= 0 && ref.PriceInputPerM <= fingerprintMaxTokenPriceUSD) ||
		!(ref.PriceOutputPerM >= 0 && ref.PriceOutputPerM <= fingerprintMaxTokenPriceUSD) {
		return common.NewMessage("Token prices must be between {{min}} and {{max}} USD per million tokens",
			map[string]any{"min": 0, "max": fingerprintMaxTokenPriceUSD})
	}
	return nil
}

// checkFingerprintReferenceSource checks where a reference's calls go, as
// the registration will make them, and seals a new key: a channel-backed
// reference must use a channel of its source's type (base URL and key
// cleared on the row); a direct one is validated with apiKey (a new key,
// sealed into the row), else its stored key, else the vendor key of its
// source (fingerprint.VendorKeyFor), and its base URL is stored in the
// source's one spelling. providers is the provider pin it will use.
func checkFingerprintReferenceSource(ref *model.FpReference, apiKey string, providers []string) error {
	if ref.ChannelId != 0 {
		ref.BaseURL, ref.APIKeyEnc = "", ""
		return checkFingerprintReferenceChannel(ref)
	}
	plainKey := apiKey
	if plainKey == "" && ref.APIKeyEnc != "" {
		stored, err := fingerprint.Open(ref.APIKeyEnc)
		if err != nil {
			return err
		}
		plainKey = string(stored)
	}
	if plainKey == "" {
		key, err := fingerprint.VendorKeyFor(ref.SourceType, ref.Vendor)
		if err != nil {
			return err
		}
		plainKey = key
	}
	err := fingerprint.ValidateDirectConfig(fingerprint.DirectConfig{
		SourceType:   ref.SourceType,
		Vendor:       ref.Vendor,
		BaseURL:      ref.BaseURL,
		APIKey:       plainKey,
		ProviderOnly: providers,
	})
	if err != nil {
		return err
	}
	// A valid base URL can only name the source's own origin, which is
	// what the executor calls; store it in one spelling.
	ref.BaseURL = fingerprint.DefaultBaseURL(ref.SourceType, ref.Vendor)
	if apiKey != "" {
		if ref.APIKeyEnc, err = fingerprint.Seal([]byte(apiKey)); err != nil {
			return err
		}
	}
	return nil
}

// DeleteFingerprintReference deletes a reference unless a building or
// active baseline, or a pending or running registration (as its target or
// one of its discriminators), uses it, and drops it from the discriminator
// lists of the other references.
func DeleteFingerprintReference(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	if _, ok := loadFingerprintReference(c, id); !ok {
		return
	}
	if err := model.DeleteFpReference(id); err != nil {
		common.ApiError(c, err)
		return
	}
	// The reference is gone either way; a list left pointing at it only
	// makes the next plan of that reference fail with a clear message.
	refs, err := model.ListFpReferences()
	if err != nil {
		common.SysError(common.LogText("fingerprint reference %d deleted, but the discriminator lists were not cleaned: %v", id, err))
	}
	for i := range refs {
		ids, err := refs[i].GetDiscriminatorIDs()
		if err != nil || !slices.Contains(ids, id) {
			continue
		}
		err = refs[i].SetDiscriminatorIDs(slices.DeleteFunc(ids, func(d int64) bool { return d == id }))
		if err == nil {
			err = model.SaveFpReference(&refs[i])
		}
		if err != nil {
			common.SysError(common.LogText("fingerprint reference %d: cannot drop discriminator %d: %v", refs[i].Id, id, err))
		}
	}
	common.ApiSuccessT(c, "Deleted successfully", nil)
}

// ---------------------------------------------------------------------------
// Registration
// ---------------------------------------------------------------------------

// PlanFingerprintRegistration estimates the registration of a reference
// with its discriminators. It calls no upstream; the returned hash is what
// the register endpoint confirms.
func PlanFingerprintRegistration(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	var req fingerprintPlanRequest
	if _, err := decodeFingerprintRequest(c, &req); err != nil {
		common.ApiErrorT(c, "Invalid request parameters: {{error}}", map[string]any{"error": err.Error()})
		return
	}
	ref, ok := loadFingerprintReference(c, id)
	if !ok {
		return
	}
	plan, err := planFingerprintRegistration(ref, req.Options)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, plan)
}

// StartFingerprintRegistration confirms a plan: it recomputes the plan,
// refuses when the hash no longer matches (the reference, a discriminator,
// the options, the settings or the method changed), creates the pending run
// and queues the fingerprint_register system task. Only one registration
// runs at a time.
func StartFingerprintRegistration(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	var req fingerprintRegisterRequest
	if _, err := decodeFingerprintRequest(c, &req); err != nil {
		common.ApiErrorT(c, "Invalid request parameters: {{error}}", map[string]any{"error": err.Error()})
		return
	}
	// A plan hash is a lower-case hex SHA-256.
	if _, err := hex.DecodeString(req.PlanHash); err != nil || len(req.PlanHash) != 64 || strings.ToLower(req.PlanHash) != req.PlanHash {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	active, err := model.GetActiveSystemTask(model.SystemTaskTypeFingerprintRegister)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if active != nil {
		common.ApiError(c, errFingerprintRegistrationRunning)
		return
	}
	ref, ok := loadFingerprintReference(c, id)
	if !ok {
		return
	}
	plan, err := planFingerprintRegistration(ref, req.Options)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if plan.Hash != req.PlanHash {
		common.ApiErrorStatus(c, http.StatusOK, errFingerprintEstimateChanged, gin.H{"data": plan})
		return
	}
	run, task, err := startFingerprintRegistration(ref, plan)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccessT(c, "Baseline registration started in the background", gin.H{
		"run_id":  run.Id,
		"task_id": task.TaskID,
		"status":  task.Status,
		"plan":    plan,
	})
}

// errFingerprintEstimateChanged refuses a registration whose plan hash no
// longer matches the confirmed one.
var errFingerprintEstimateChanged = common.NewMessage("The estimate has changed, please review it again")

// startFingerprintRegistration creates the pending run of a confirmed plan
// and queues its fingerprint_register task: the start of POST
// /references/:id/register and of POST /quick-setup/register (the
// registration queue starts its rows in startNextQueuedRegistration). A
// run whose task could not be queued is closed.
func startFingerprintRegistration(ref *model.FpReference, plan fingerprint.RegistrationPlan) (*model.FpRun, *model.SystemTask, error) {
	run, err := fingerprint.NewRegistrationRun(ref, plan)
	if err != nil {
		return nil, nil, err
	}
	if err := model.CreateFpRun(run); err != nil {
		return nil, nil, err
	}
	task, err := queueFingerprintRegistration(run, plan.Hash, plan.Options)
	if err != nil {
		return nil, nil, err
	}
	// A queued registration of the reference dropped earlier is settled by
	// this start: the console stops asking to confirm it again.
	if err := model.DismissDroppedFpRegistration(ref.Id, fingerprintNow()); err != nil {
		common.SysError(common.LogText("fingerprint registration queue: cannot dismiss the dropped item of reference %d: %v", ref.Id, err))
	}
	return run, task, nil
}

// ResumeFingerprintRegistration queues an unfinished registration run (a
// baseline registration or a LINEUP pool generation) again: one that
// failed or was cancelled, or one whose node stopped while it ran. The run
// resumes after its last committed step, and refuses to start if anything
// its confirmed plan depends on changed since. A LINEUP pool generation,
// like its start, resumes only while audits are enabled.
func ResumeFingerprintRegistration(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	run, ok := loadFingerprintRun(c, id)
	if !ok {
		return
	}
	if !slices.Contains([]string{model.FpRunKindBaseline, model.FpRunKindLineupPool, model.FpRunKindFillerPool}, run.Kind) {
		common.ApiErrorT(c, "Fingerprint run {{id}} is not a baseline registration", map[string]any{"id": run.Id})
		return
	}
	if run.Kind != model.FpRunKindBaseline && !fingerprintAuditsEnabled(c) {
		return
	}
	if run.Status == model.FpRunStatusSucceeded {
		common.ApiErrorT(c, "This registration has already succeeded")
		return
	}
	active, err := model.GetActiveSystemTask(model.SystemTaskTypeFingerprintRegister)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if active != nil {
		common.ApiError(c, errFingerprintRegistrationRunning)
		return
	}
	var progress fingerprint.RegistrationProgress
	if err := common.UnmarshalJsonStr(run.Progress, &progress); err != nil {
		common.SysError(common.LogText("fingerprint run %d has no readable progress: %v", run.Id, err))
		common.ApiErrorT(c, "Fingerprint run {{id}} has unreadable stored data", map[string]any{"id": run.Id})
		return
	}
	task, ok := enqueueFingerprintRegistration(c, run, progress.PlanHash, progress.Options)
	if !ok {
		return
	}
	data := gin.H{"run_id": run.Id, "task_id": task.TaskID, "status": task.Status}
	if run.Kind != model.FpRunKindBaseline {
		common.ApiSuccess(c, data)
		return
	}
	common.ApiSuccessT(c, "Baseline registration started in the background", data)
}

// planFingerprintRegistration plans the registration of ref with the
// discriminators it lists. Besides the plan's own checks it opens the
// source of every reference involved (its sealed key, or its channel), so a
// registration that cannot reach a source is refused before any spending.
func planFingerprintRegistration(ref *model.FpReference, opts fingerprint.RegistrationOptions) (fingerprint.RegistrationPlan, error) {
	ids, err := ref.GetDiscriminatorIDs()
	if err != nil {
		common.SysError(common.LogText("fingerprint reference %d has an unreadable discriminator list: %v", ref.Id, err))
		return fingerprint.RegistrationPlan{}, common.NewMessage("Reference {{id}} has unreadable stored data", map[string]any{"id": ref.Id})
	}
	rows, err := model.GetFpReferencesByIDs(ids)
	if err != nil {
		return fingerprint.RegistrationPlan{}, err
	}
	discs := make([]*model.FpReference, len(rows))
	for i := range rows {
		discs[i] = &rows[i]
	}
	for _, id := range ids {
		if !slices.ContainsFunc(rows, func(r model.FpReference) bool { return r.Id == id }) {
			return fingerprint.RegistrationPlan{}, common.NewMessage("Discriminator reference {{id}} does not exist",
				map[string]any{"id": id})
		}
	}
	plan, err := fingerprint.PlanRegistration(ref, discs, opts, nil)
	if err != nil {
		return fingerprint.RegistrationPlan{}, err
	}
	for _, r := range append([]*model.FpReference{ref}, discs...) {
		if _, err := fingerprint.ReferenceDirectConfig(r); err != nil {
			return fingerprint.RegistrationPlan{}, err
		}
	}
	return plan, nil
}

// enqueueFingerprintRegistration queues the fingerprint_register task of a
// run and answers the request itself when that fails (see
// queueFingerprintRegistration).
func enqueueFingerprintRegistration(c *gin.Context, run *model.FpRun, planHash string, opts fingerprint.RegistrationOptions) (*model.SystemTask, bool) {
	task, err := queueFingerprintRegistration(run, planHash, opts)
	if err != nil {
		common.ApiError(c, err)
		return nil, false
	}
	return task, true
}

// queueFingerprintRegistration queues the fingerprint_register task of a
// run. A run whose task could not be queued is closed with the reason, so
// it never counts as running.
func queueFingerprintRegistration(run *model.FpRun, planHash string, opts fingerprint.RegistrationOptions) (*model.SystemTask, error) {
	task, created, err := service.EnqueueSystemTask(model.SystemTaskTypeFingerprintRegister, fingerprintRegisterPayload{
		ReferenceID: run.ReferenceId,
		RunID:       run.Id,
		PlanHash:    planHash,
		Options:     opts,
	})
	if err != nil {
		if run.Status == model.FpRunStatusPending {
			closeFingerprintRun(run.Id, model.FpRunStatusFailed, err.Error())
		}
		return nil, err
	}
	if !created {
		// Another registration was queued in between.
		if run.Status == model.FpRunStatusPending {
			closeFingerprintRun(run.Id, model.FpRunStatusCancelled, errFingerprintRegistrationRunning.Error())
		}
		return nil, errFingerprintRegistrationRunning
	}
	return task, nil
}

// closeFingerprintRun ends a run that did not finish by itself; a run that
// already ended (succeeded, failed or cancelled) is left as it is. A
// registration baseline still being built is marked failed with it, so that
// it never counts as a registered baseline.
func closeFingerprintRun(runID int64, status, reason string) {
	run, err := model.GetFpRun(runID)
	if err != nil {
		common.SysError(common.LogText("fingerprint run %d: cannot record its end: %v", runID, err))
		return
	}
	if run.Status != model.FpRunStatusPending && run.Status != model.FpRunStatusRunning {
		return
	}
	err = model.UpdateFpRun(runID, map[string]any{
		"status":      status,
		"error":       reason,
		"finished_at": common.GetTimestamp(),
	})
	if err != nil {
		common.SysError(common.LogText("fingerprint run %d: cannot record its end: %v", runID, err))
		return
	}
	if run.BaselineId == 0 {
		return
	}
	if err := model.FailBuildingFpBaseline(run.BaselineId); err != nil {
		common.SysError(common.LogText("fingerprint run %d: cannot mark baseline %d failed: %v", runID, run.BaselineId, err))
	}
}

// fingerprintRegisterHandler runs a confirmed baseline registration
// (fingerprint_register). An administrator queues it through the register
// or resume endpoint; it is never scheduled. It lives in the controller
// because service/fingerprint cannot import service, which owns the
// progress reporter.
type fingerprintRegisterHandler struct{}

func (fingerprintRegisterHandler) Type() string { return model.SystemTaskTypeFingerprintRegister }

func (fingerprintRegisterHandler) Run(ctx context.Context, task *model.SystemTask, runnerID string) {
	payload := fingerprintRegisterPayload{}
	if err := task.DecodePayload(&payload); err != nil {
		finishSystemTaskHandler(task, runnerID, model.SystemTaskStatusFailed, nil, err)
		return
	}
	if payload.RunID <= 0 {
		finishSystemTaskHandler(task, runnerID, model.SystemTaskStatusFailed, nil,
			fmt.Errorf("fingerprint registration task %s has no run id", task.TaskID))
		return
	}
	err := runFingerprintRegistrationRecovered(ctx, payload.RunID, service.NewSystemTaskProgressReporter(task, runnerID))
	summary := fingerprintRegisterSummary{RunID: payload.RunID}
	if run, getErr := model.GetFpRun(payload.RunID); getErr == nil {
		summary.BaselineID = run.BaselineId
		summary.Status = run.Status
		summary.CostUSD = run.CostEstimate
		summary.TokensUsed = run.TokensUsed
	}
	status := model.SystemTaskStatusSucceeded
	if err != nil {
		status = model.SystemTaskStatusFailed
	}
	finishSystemTaskHandler(task, runnerID, status, summary, err)
}

// runFingerprintRegistrationRecovered runs a registration outside gin's
// recovery: a panic is logged and closes the run as failed instead of
// leaving it running until the task lease expires. Only the panic value's
// type is logged, with the stack: the value can carry probe or answer text.
func runFingerprintRegistrationRecovered(ctx context.Context, runID int64, report func(processed, total int)) (err error) {
	defer func() {
		if r := recover(); r != nil {
			common.SysError(common.LogText("fingerprint registration run %d panicked: %T\n%s", runID, r, string(debug.Stack())))
			err = common.NewMessage("The registration stopped because of an internal error")
			closeFingerprintRun(runID, model.FpRunStatusFailed, err.Error())
		}
	}()
	return fingerprint.RunRegistration(ctx, runID, report)
}

// fingerprintPassive is this node's passive aggregator, which
// RegisterScheduledSystemTasks starts; nil before that (and in tests).
var fingerprintPassive atomic.Pointer[fingerprint.PassiveAggregator]

// fingerprintSystemTaskHandlers are the handlers of every fingerprint
// system task but none of phase 5's fingerprint_sentinel (dr §17): the
// manual registration and framing tasks, and the scheduled runner, log and
// passive tasks. Each body runs inside runFingerprintTask's recover guard.
func fingerprintSystemTaskHandlers() []service.SystemTaskHandler {
	hourly := func() time.Duration { return time.Hour }
	auditTask := func(taskType string, run func(ctx context.Context, report func(done, total int)) (any, error)) fingerprintTask {
		return fingerprintTask{
			taskType: taskType,
			enabled:  func() bool { return fingerprint.AuditTaskEnabled(taskType) },
			interval: func() time.Duration { return fingerprint.AuditTaskInterval(taskType) },
			run:      run,
		}
	}
	// The log tasks run once the log exists, whether or not audits are
	// enabled: a log keeps being checkpointed and anchored, and a promised
	// batch reveal keeps its date (dt §6.3, §7.4, §8).
	logTask := func(taskType string, run func(ctx context.Context) (any, error)) fingerprintTask {
		return fingerprintTask{
			taskType: taskType,
			enabled:  fingerprint.LogTaskEnabled,
			interval: hourly,
			run: func(ctx context.Context, _ func(done, total int)) (any, error) {
				summary, err := run(ctx)
				if errors.Is(err, fingerprint.ErrLogNotInitialized) {
					return nil, nil
				}
				return summary, err
			},
		}
	}
	now := func() int64 { return fingerprint.CurrentDeps().Now().Unix() }
	return []service.SystemTaskHandler{
		fingerprintRegisterHandler{},
		fingerprintFramingHandler{},
		auditTask(model.SystemTaskTypeFingerprintE2E, func(ctx context.Context, report func(done, total int)) (any, error) {
			return fingerprint.RunAuditTick(ctx, model.FpRunKindE2E, report)
		}),
		auditTask(model.SystemTaskTypeFingerprintConfirm, func(ctx context.Context, report func(done, total int)) (any, error) {
			return fingerprint.RunAuditTick(ctx, model.FpRunKindConfirm, report)
		}),
		auditTask(model.SystemTaskTypeFingerprintChannelDiag, func(ctx context.Context, report func(done, total int)) (any, error) {
			return fingerprint.RunAuditTick(ctx, model.FpRunKindChannel, report)
		}),
		auditTask(model.SystemTaskTypeFingerprintReference, func(ctx context.Context, report func(done, total int)) (any, error) {
			return fingerprint.RunReferenceTask(ctx, report)
		}),
		auditTask(model.SystemTaskTypeFingerprintMaintenance, func(ctx context.Context, _ func(done, total int)) (any, error) {
			return fingerprint.RunMaintenance(ctx, now())
		}),
		logTask(model.SystemTaskTypeFingerprintLogCheckpoint, func(ctx context.Context) (any, error) {
			return fingerprint.SignCheckpoint(ctx)
		}),
		logTask(model.SystemTaskTypeFingerprintLogAnchor, func(ctx context.Context) (any, error) {
			return fingerprint.RunAnchorTask(ctx)
		}),
		logTask(model.SystemTaskTypeFingerprintBatchLifecycle, func(ctx context.Context) (any, error) {
			return fingerprint.RunBatchLifecycle(ctx, now())
		}),
		fingerprintTask{
			taskType: model.SystemTaskTypeFingerprintQuickCheck,
			enabled:  fingerprint.QuickCheckTaskEnabled,
			interval: func() time.Duration { return 5 * time.Minute },
			run: func(ctx context.Context, _ func(done, total int)) (any, error) {
				return runFingerprintQuickCheckTask(ctx, now())
			},
		},
		fingerprintTask{
			taskType: model.SystemTaskTypeFingerprintPassive,
			enabled:  func() bool { return operation_setting.GetFingerprintSetting().Enabled },
			interval: hourly,
			run: func(ctx context.Context, _ func(done, total int)) (any, error) {
				return fingerprint.RunPassiveMaintenance(ctx, now())
			},
		},
	}
}

// fingerprintTask is a scheduled fingerprint system task. The runner, log
// and passive work keeps its state in the database, so a failed or
// panicking run leaves its rows for the next run to resume.
type fingerprintTask struct {
	taskType string
	enabled  func() bool
	interval func() time.Duration
	run      func(ctx context.Context, report func(done, total int)) (any, error)
}

func (t fingerprintTask) Type() string { return t.taskType }

func (t fingerprintTask) Enabled() bool { return t.enabled() }

func (t fingerprintTask) Interval() time.Duration { return t.interval() }

func (fingerprintTask) NewPayload() any { return nil }

func (t fingerprintTask) Run(ctx context.Context, task *model.SystemTask, runnerID string) {
	report := service.NewSystemTaskProgressReporter(task, runnerID)
	summary, err := runFingerprintTask(t.taskType, func() (any, error) { return t.run(ctx, report) })
	status := model.SystemTaskStatusSucceeded
	if err != nil {
		status = model.SystemTaskStatusFailed
	}
	finishSystemTaskHandler(task, runnerID, status, summary, err)
}

// errFingerprintTaskPanicked is the error of a fingerprint task whose body
// panicked.
var errFingerprintTaskPanicked = common.NewMessage("The fingerprint task stopped because of an internal error")

// runFingerprintTask runs the body of a fingerprint system task outside
// gin's recovery: a panic is logged with the type of its value and the
// stack, never the value, which can carry probe or answer text (dr §17,
// §19), and returned as errFingerprintTaskPanicked.
func runFingerprintTask(taskType string, run func() (any, error)) (summary any, err error) {
	defer func() {
		if r := recover(); r != nil {
			common.SysError(common.LogText("fingerprint task %s panicked: %T\n%s", taskType, r, string(debug.Stack())))
			summary, err = nil, errFingerprintTaskPanicked
		}
	}()
	return run()
}

// fingerprintFramingPayload is the payload of a fingerprint_framing task:
// the framing run the admin endpoint created for the reference after the
// plan with plan_hash was confirmed (dp §11.1, §11.2).
type fingerprintFramingPayload struct {
	ReferenceID int64  `json:"reference_id"`
	RunID       int64  `json:"run_id"`
	PlanHash    string `json:"plan_hash"`
}

// fingerprintFramingHandler runs a confirmed token framing measurement
// (fingerprint_framing). An administrator queues it; it is never scheduled.
// The measurement fails and settles its own run on a panic after it
// started it; a run another worker started, or that ended meanwhile, is
// left alone.
type fingerprintFramingHandler struct{}

func (fingerprintFramingHandler) Type() string { return model.SystemTaskTypeFingerprintFraming }

func (fingerprintFramingHandler) Run(ctx context.Context, task *model.SystemTask, runnerID string) {
	payload := fingerprintFramingPayload{}
	if err := task.DecodePayload(&payload); err != nil {
		finishSystemTaskHandler(task, runnerID, model.SystemTaskStatusFailed, nil, err)
		return
	}
	if payload.RunID <= 0 {
		finishSystemTaskHandler(task, runnerID, model.SystemTaskStatusFailed, nil,
			fmt.Errorf("fingerprint framing task %s has no run id", task.TaskID))
		return
	}
	_, err := runFingerprintTask(task.Type, func() (any, error) {
		return nil, fingerprint.RunFramingMeasurement(ctx, payload.RunID)
	})
	if errors.Is(err, fingerprint.ErrFramingClaimLost) {
		err = nil
	}
	summary := fingerprintRegisterSummary{RunID: payload.RunID}
	if run, getErr := model.GetFpRun(payload.RunID); getErr == nil {
		summary.Status = run.Status
		summary.CostUSD = run.CostEstimate
		summary.TokensUsed = run.TokensUsed
	}
	status := model.SystemTaskStatusSucceeded
	if err != nil {
		status = model.SystemTaskStatusFailed
	}
	finishSystemTaskHandler(task, runnerID, status, summary, err)
}

// checkFingerprintAuditGroup is Deps.AuditGroupCheck (dx §2.3): the user
// group of an audit account must exist and can neither be nor use the
// reference group, and neither can the auto groups of an "auto" token.
func checkFingerprintAuditGroup(userGroup, tokenGroup string) error {
	if !ratio_setting.ContainsGroupRatio(userGroup) {
		return common.NewMessage("Group {{group}} does not exist", map[string]any{"group": userGroup})
	}
	leak := common.NewMessage("Group {{group}} can use the reference group and cannot be audited", map[string]any{"group": userGroup})
	if userGroup == fingerprint.ReferenceGroup {
		return leak
	}
	if _, ok := service.GetUserUsableGroups(userGroup)[fingerprint.ReferenceGroup]; ok {
		return leak
	}
	if tokenGroup == "auto" && slices.Contains(service.GetUserAutoGroup(userGroup), fingerprint.ReferenceGroup) {
		return leak
	}
	return nil
}

// fingerprintChannelCandidates is Deps.ChannelCandidates (dr §12.1): the
// enabled channels with an enabled ability for publicModel, or its routing
// name, in a group that the user group group can use ("auto" standing for
// its auto groups), one entry per ability. The reference group and any
// channel that belongs to it are left out.
func fingerprintChannelCandidates(group, publicModel string) ([]fingerprint.ChannelCandidate, error) {
	candidates, err := fingerprintChannelCandidatesMany(group, []string{publicModel})
	if err != nil {
		return nil, err
	}
	return candidates[publicModel], nil
}

// fingerprintChannelCandidatesMany is Deps.ChannelCandidatesMany: the
// candidates of fingerprintChannelCandidates for several public names of
// one group, read in one abilities statement and one channel statement per
// 500 names or channels, whatever the number of names.
func fingerprintChannelCandidatesMany(group string, publicModels []string) (map[string][]fingerprint.ChannelCandidate, error) {
	out := make(map[string][]fingerprint.ChannelCandidate, len(publicModels))
	groups := fingerprintUsableGroups(group)
	if len(groups) == 0 || len(publicModels) == 0 {
		return out, nil
	}
	// Each name is served under itself and under its routing name.
	servedAs := map[string][]string{}
	var names []string
	for _, publicModel := range publicModels {
		for _, name := range []string{publicModel, ratio_setting.RoutingMatchModelName(publicModel)} {
			if name == "" || slices.Contains(servedAs[name], publicModel) {
				continue
			}
			if len(servedAs[name]) == 0 {
				names = append(names, name)
			}
			servedAs[name] = append(servedAs[name], publicModel)
		}
	}
	var abilities []model.Ability
	for start := 0; start < len(names); start += 500 {
		var chunk []model.Ability
		if err := model.DB.Where(map[string]any{"group": groups, "model": names[start:min(start+500, len(names))], "enabled": true}).
			Find(&chunk).Error; err != nil {
			return nil, err
		}
		abilities = append(abilities, chunk...)
	}
	if len(abilities) == 0 {
		return out, nil
	}
	ids := make([]int, 0, len(abilities))
	for _, a := range abilities {
		ids = append(ids, a.ChannelId)
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	usable := make(map[int]int, len(ids))
	for start := 0; start < len(ids); start += 500 {
		channels, err := model.GetChannelsByIds(ids[start:min(start+500, len(ids))])
		if err != nil {
			return nil, err
		}
		for _, ch := range channels {
			if ch.Status == common.ChannelStatusEnabled && !slices.Contains(ch.GetGroups(), fingerprint.ReferenceGroup) {
				usable[ch.Id] = ch.Type
			}
		}
	}
	for _, a := range abilities {
		channelType, ok := usable[a.ChannelId]
		if !ok {
			continue
		}
		candidate := fingerprint.ChannelCandidate{ID: a.ChannelId, Type: channelType, Weight: a.Weight}
		if a.Priority != nil {
			candidate.Priority = int(*a.Priority)
		}
		served := servedAs[a.Model]
		if len(served) == 0 {
			// MySQL matched the name without regard to case.
			for name, list := range servedAs {
				if strings.EqualFold(name, a.Model) {
					served = append(served, list...)
				}
			}
		}
		for _, publicModel := range served {
			out[publicModel] = append(out[publicModel], candidate)
		}
	}
	return out, nil
}

// initFingerprintLog creates the transparency log (fingerprint.InitLog,
// dt §4.3) and then queues the checkpoint, anchor and batch lifecycle
// tasks, so that a first checkpoint whose signing failed is retried and
// the first anchor and batch commits do not wait for the next scheduler
// pass. A task that cannot be queued is logged; its hourly schedule
// still runs it.
func initFingerprintLog(ctx context.Context) (fingerprint.LogInitResult, error) {
	result, err := fingerprint.InitLog(ctx)
	if err != nil {
		return result, err
	}
	for _, taskType := range []string{model.SystemTaskTypeFingerprintLogCheckpoint, model.SystemTaskTypeFingerprintLogAnchor,
		model.SystemTaskTypeFingerprintBatchLifecycle} {
		if _, _, err := service.EnqueueSystemTask(taskType, nil); err != nil {
			common.SysError(common.LogText("fingerprint log genesis: task %s could not be queued: %v", taskType, err))
		}
	}
	return result, nil
}

// ---------------------------------------------------------------------------
// Runs, baselines, batches, methods and evaluations
// ---------------------------------------------------------------------------

// ListFingerprintRuns pages through the runs, newest first (?kind=,
// ?model_key=).
func ListFingerprintRuns(c *gin.Context) {
	kind, modelKey := c.Query("kind"), c.Query("model_key")
	if len(kind) > 16 || strings.ContainsFunc(kind, func(r rune) bool { return (r < 'a' || r > 'z') && r != '_' }) ||
		len(modelKey) > fingerprintMaxModelKeyBytes {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	pageInfo := logPageQuery(c)
	runs, total, err := model.ListFpRuns(kind, modelKey, pageInfo.GetStartIdx(), pageInfo.GetPageSize())
	if err != nil {
		common.ApiError(c, err)
		return
	}
	items := make([]fingerprintRunResponse, len(runs))
	for i := range runs {
		items[i] = fingerprintRunView(&runs[i])
	}
	pageInfo.SetTotal(int(total))
	pageInfo.SetItems(items)
	common.ApiSuccess(c, pageInfo)
}

// GetFingerprintRun answers a run's status and progress, with its system
// task while that is queued or running. An audit run (e2e, confirm,
// channel, drift) carries its stored audit record, which holds no probe or
// answer text; an e2e or confirm run the channel runs it queued; a channel
// run its channel. Registration runs never carry their layer results.
func GetFingerprintRun(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	run, ok := loadFingerprintRun(c, id)
	if !ok {
		return
	}
	view := fingerprintRunView(run)
	switch run.Kind {
	case model.FpRunKindE2E, model.FpRunKindConfirm, model.FpRunKindChannel, model.FpRunKindDrift:
		var record fingerprint.AuditRecord
		if run.LayerResults != "" && common.UnmarshalJsonStr(string(run.LayerResults), &record) == nil {
			view.Audit = &record
		}
	}
	switch run.Kind {
	case model.FpRunKindE2E, model.FpRunKindConfirm:
		channelRuns, err := fingerprint.ListChannelRunsOfTrigger(run)
		if err != nil {
			common.ApiError(c, err)
			return
		}
		view.ChannelRuns = channelRuns
	case model.FpRunKindChannel:
		view.ChannelId = run.ChannelId
		if channel, err := model.GetChannelById(run.ChannelId, false); err == nil {
			view.ChannelName = channel.Name
		}
	}
	if slices.Contains([]string{model.FpRunKindBaseline, model.FpRunKindLineupPool, model.FpRunKindFillerPool}, run.Kind) {
		task, err := model.GetActiveSystemTask(model.SystemTaskTypeFingerprintRegister)
		if err != nil {
			common.ApiError(c, err)
			return
		}
		var payload fingerprintRegisterPayload
		if task != nil && task.DecodePayload(&payload) == nil && payload.RunID == run.Id {
			response := task.ToResponse()
			view.Task = &response
		}
	}
	common.ApiSuccess(c, view)
}

// ListFingerprintBaselines pages through the baselines, newest first
// (?model_key=), without their data.
func ListFingerprintBaselines(c *gin.Context) {
	modelKey := strings.TrimSpace(c.Query("model_key"))
	if len(modelKey) > fingerprintMaxModelKeyBytes {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	pageInfo := logPageQuery(c)
	baselines, total, err := model.ListFpBaselines(modelKey, pageInfo.GetStartIdx(), pageInfo.GetPageSize())
	if err != nil {
		common.ApiError(c, err)
		return
	}
	items := make([]fingerprintBaselineResponse, len(baselines))
	for i := range baselines {
		items[i] = fingerprintBaselineView(&baselines[i])
	}
	pageInfo.SetTotal(int(total))
	pageInfo.SetItems(items)
	common.ApiSuccess(c, pageInfo)
}

// GetFingerprintBaseline answers a baseline with its data and calibration
// report. Both are decoded into their types and encoded again, so a member
// those types do not declare is never passed on; the probe items stay in
// their sealed batches.
func GetFingerprintBaseline(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	baseline, err := model.GetFpBaseline(id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		common.ApiErrorT(c, "Fingerprint baseline not found")
		return
	}
	if err != nil {
		common.ApiError(c, err)
		return
	}
	view := fingerprintBaselineView(baseline)
	if baseline.Data != "" {
		var data fingerprint.BaselineData
		if err := common.UnmarshalJsonStr(string(baseline.Data), &data); err != nil {
			common.SysError(common.LogText("fingerprint baseline %d: unreadable data: %v", baseline.Id, err))
		} else {
			view.Data = &data
		}
	}
	if baseline.Calibration != "" {
		var report fingerprint.CalibrationReport
		if err := common.UnmarshalJsonStr(string(baseline.Calibration), &report); err != nil {
			common.SysError(common.LogText("fingerprint baseline %d: unreadable calibration: %v", baseline.Id, err))
		} else {
			view.Calibration = &report
		}
	}
	common.ApiSuccess(c, view)
}

// ListFingerprintBatches pages through the probe batches, oldest first
// (?layer=&model_key=&status=&baseline_id=). Only their metadata: the
// content never leaves the server through this API.
func ListFingerprintBatches(c *gin.Context) {
	filter := model.FpProbeBatchFilter{
		Layer:    c.Query("layer"),
		ModelKey: strings.TrimSpace(c.Query("model_key")),
		Status:   c.Query("status"),
	}
	baselineID, ok := fingerprintQueryID(c, "baseline_id")
	if !ok ||
		(filter.Layer != "" && !slices.Contains(fingerprintBatchLayers, filter.Layer)) ||
		(filter.Status != "" && !slices.Contains(fingerprintBatchStatuses, filter.Status)) ||
		len(filter.ModelKey) > fingerprintMaxModelKeyBytes {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	filter.BaselineID = baselineID
	pageInfo := logPageQuery(c)
	batches, total, err := model.ListFpProbeBatches(filter, pageInfo.GetStartIdx(), pageInfo.GetPageSize())
	if err != nil {
		common.ApiError(c, err)
		return
	}
	pageInfo.SetTotal(int(total))
	pageInfo.SetItems(batches)
	common.ApiSuccess(c, pageInfo)
}

// ListFingerprintMethods lists the method versions, newest first, and
// whether the current settings differ from the active version (activating
// would then create a new one).
func ListFingerprintMethods(c *gin.Context) {
	versions, err := model.ListFpMethodVersions()
	if err != nil {
		common.ApiError(c, err)
		return
	}
	items := make([]fingerprintMethodResponse, len(versions))
	activeVersion := ""
	settingsChanged := true
	for i := range versions {
		items[i] = fingerprintMethodView(&versions[i])
		if versions[i].Status != model.FpMethodStatusActive || activeVersion != "" {
			continue
		}
		activeVersion = versions[i].Version
		changed, err := fingerprint.MethodSettingsChanged(&versions[i])
		if err != nil {
			common.ApiError(c, err)
			return
		}
		settingsChanged = changed
	}
	common.ApiSuccess(c, gin.H{
		"versions":         items,
		"active_version":   activeVersion,
		"settings_changed": settingsChanged,
	})
}

// ActivateFingerprintMethod snapshots the current settings into a new
// active method version. When they equal the active version, nothing
// changes and that version is returned.
func ActivateFingerprintMethod(c *gin.Context) {
	previous, err := model.GetActiveFpMethodVersion()
	if err != nil {
		common.ApiError(c, err)
		return
	}
	version, err := fingerprint.ActivateMethod(fingerprint.CurrentMethodDefinition(nil), common.GetTimestamp())
	if err != nil {
		common.ApiError(c, err)
		return
	}
	created := previous == nil || previous.Id != version.Id
	data := gin.H{"created": created, "version": fingerprintMethodView(version)}
	params := map[string]any{"version": version.Version}
	if !created {
		common.ApiSuccessT(c, "The current settings match the active method version {{version}}", data, params)
		return
	}
	common.ApiSuccessT(c, "Method version {{version}} is now active", data, params)
}

// ListFingerprintEvals lists the evaluation scenarios of a baseline
// (?baseline_id=, required: each carries its full p-value lists).
func ListFingerprintEvals(c *gin.Context) {
	baselineID, ok := fingerprintQueryID(c, "baseline_id")
	if !ok || baselineID == 0 {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	results, err := model.ListFpEvalResults(baselineID)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	items := make([]fingerprintEvalResponse, len(results))
	for i, r := range results {
		items[i] = fingerprintEvalResponse{
			Id:            r.Id,
			MethodVersion: r.MethodVersion,
			BaselineId:    r.BaselineId,
			Scenario:      r.Scenario,
			N:             r.N,
			Detections:    r.Detections,
			CiLo:          r.CiLo,
			CiHi:          r.CiHi,
			FprValues:     fingerprintStoredJSON(string(r.FprValues)),
			Detail:        fingerprintStoredJSON(r.Detail),
			CreatedAt:     r.CreatedAt,
			LogIndex:      r.LogIndex,
		}
	}
	common.ApiSuccess(c, items)
}

// ---------------------------------------------------------------------------
// Overview
// ---------------------------------------------------------------------------

// GetFingerprintAdminStatus answers the system overview (ds §4.1): what is
// configured, what is queued and the warnings that keep audits from running
// as configured. It names no channel and no group.
func GetFingerprintAdminStatus(c *gin.Context) {
	overview, err := fingerprint.BuildAdminOverviewAt(c.Request.Context(), fingerprintNow(), c.Query("fresh") == "1")
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, overview)
}

// ---------------------------------------------------------------------------
// Passive observation (dp §11.2)
// ---------------------------------------------------------------------------

// fingerprintPassiveAlarmResponse is a passive alarm as root sees it, with
// its channel id (the model struct hides it from every other view).
type fingerprintPassiveAlarmResponse struct {
	model.FpPassiveAlarm
	ChannelId int               `json:"channel_id"`
	Statistic common.RawMessage `json:"statistic"`
}

// GetFingerprintPassiveSummary summarizes the passive statistics of every
// (model, channel) pair over the current and reference windows
// (?model_key=&channel_id=, exact matches).
func GetFingerprintPassiveSummary(c *gin.Context) {
	// Nothing but counts of the users' requests, for each model and channel.
	if !canSeeSiteTotals(c) {
		common.ApiErrorStatus(c, http.StatusForbidden, common.NewMessage("Unauthorized, insufficient privileges"))
		return
	}
	modelKey := c.Query("model_key")
	channelID, ok := fingerprintQueryID(c, "channel_id")
	if !ok || len(modelKey) > fingerprintMaxModelKeyBytes || channelID > math.MaxInt32 {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	view, err := fingerprint.PassiveAdminSummary(c.Request.Context(), fingerprintNow(), modelKey, int(channelID))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, view)
}

// ListFingerprintPassiveAlarms pages through the passive alarms, newest
// first (?model_key=&detector=).
func ListFingerprintPassiveAlarms(c *gin.Context) {
	filter := model.FpPassiveAlarmFilter{ModelKey: c.Query("model_key"), Detector: c.Query("detector")}
	if len(filter.ModelKey) > fingerprintMaxModelKeyBytes || len(filter.Detector) > 32 {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	pageInfo := logPageQuery(c)
	alarms, total, err := model.ListFpPassiveAlarms(filter, pageInfo.GetStartIdx(), pageInfo.GetPageSize())
	if err != nil {
		common.ApiError(c, err)
		return
	}
	items := make([]fingerprintPassiveAlarmResponse, len(alarms))
	for i, a := range alarms {
		items[i] = fingerprintPassiveAlarmResponse{FpPassiveAlarm: a, ChannelId: a.ChannelId, Statistic: fingerprintStoredJSON(a.Statistic)}
	}
	pageInfo.SetTotal(int(total))
	pageInfo.SetItems(items)
	common.ApiSuccess(c, pageInfo)
}

// GetFingerprintPassiveRuntime answers the counters of the passive
// aggregator of the node serving this request only: each node aggregates
// its own traffic.
func GetFingerprintPassiveRuntime(c *gin.Context) {
	// Nothing but counts of the users' requests, for each model and channel.
	if !canSeeSiteTotals(c) {
		common.ApiErrorStatus(c, http.StatusForbidden, common.NewMessage("Unauthorized, insufficient privileges"))
		return
	}
	aggregator := fingerprintPassive.Load()
	data := gin.H{"running": aggregator != nil, "runtime": fingerprint.PassiveRuntime{}}
	if aggregator != nil {
		data["runtime"] = aggregator.Runtime()
	}
	common.ApiSuccess(c, data)
}

// GetFingerprintFraming answers the token framing of reference :id: the
// framing the passive token check uses and the stored measurements. Only
// an OpenAI reference has one (the token check and its measurement are
// OpenAI only).
func GetFingerprintFraming(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	ref, ok := loadFingerprintReference(c, id)
	if !ok {
		return
	}
	if ref.Vendor != fingerprint.VendorOpenAI {
		common.ApiErrorT(c, "The token framing of this reference is not available")
		return
	}
	view, err := fingerprint.ReferenceFramingStatus(ref)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, view)
}

// PlanFingerprintFraming estimates the token framing measurement of
// reference :id without calling any upstream; its hash is what the start
// endpoint confirms.
func PlanFingerprintFraming(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	var req struct{}
	if _, err := decodeFingerprintRequest(c, &req); err != nil {
		common.ApiErrorT(c, "Invalid request parameters: {{error}}", map[string]any{"error": err.Error()})
		return
	}
	ref, ok := loadFingerprintReference(c, id)
	if !ok {
		return
	}
	plan, err := fingerprint.PlanFramingMeasurement(ref, nil)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, plan)
}

// fingerprintPlanHashRequest confirms a plan by its hash.
type fingerprintPlanHashRequest struct {
	PlanHash string `json:"plan_hash"`
}

// StartFingerprintFraming confirms a framing plan: it recomputes the plan,
// refuses on a hash mismatch, creates the framing run with its planned
// requests and queues the fingerprint_framing task. The measurement only
// serves the passive token check, so it is refused while passive
// statistics are off (audits disabled, or a sample rate of 0).
func StartFingerprintFraming(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	var req fingerprintPlanHashRequest
	if _, err := decodeFingerprintRequest(c, &req); err != nil {
		common.ApiErrorT(c, "Invalid request parameters: {{error}}", map[string]any{"error": err.Error()})
		return
	}
	if !fingerprintPlanHashValid(req.PlanHash) {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if s := operation_setting.GetFingerprintSetting(); !s.Enabled || !(s.PassiveSampleRate > 0) {
		common.ApiErrorT(c, "Passive statistics are disabled")
		return
	}
	ref, ok := loadFingerprintReference(c, id)
	if !ok {
		return
	}
	run, err := fingerprint.CreateFramingRun(ref, req.PlanHash)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	task, created, err := service.EnqueueSystemTask(model.SystemTaskTypeFingerprintFraming, fingerprintFramingPayload{
		ReferenceID: ref.Id, RunID: run.Id, PlanHash: req.PlanHash,
	})
	if err != nil || !created {
		// A run whose task was not queued never counts as running.
		var refusal error = errFingerprintFramingRunning
		if err != nil {
			refusal = err
		}
		closeFingerprintRun(run.Id, model.FpRunStatusCancelled, refusal.Error())
		common.ApiError(c, refusal)
		return
	}
	common.ApiSuccess(c, gin.H{"run_id": run.Id, "task_id": task.TaskID, "status": task.Status})
}

// errFingerprintFramingRunning refuses a framing measurement while another
// one is queued or running: the framing task takes one run at a time.
var errFingerprintFramingRunning = common.NewMessage("A token framing measurement is already running")

// ---------------------------------------------------------------------------
// End-to-end audits and audit accounts (dx §4.2)
// ---------------------------------------------------------------------------

// fingerprintAuditAccountResponse is an audit account as root sees it: its
// user and token ids, groups, balance and last check. The key, the password
// and the top-ups are never part of it. OldTokenLive marks a retired
// account whose token is still live (its revocation failed).
type fingerprintAuditAccountResponse struct {
	Id              int64  `json:"id"`
	UserId          int    `json:"user_id"`
	Username        string `json:"username"`
	TokenId         int    `json:"token_id"`
	AccountGroup    string `json:"account_group"`
	TokenGroup      string `json:"token_group"`
	Status          string `json:"status"`
	Quota           int    `json:"quota"`
	UsedQuota       *int   `json:"used_quota,omitempty"` // for readers of the site's totals
	CreatedAt       int64  `json:"created_at"`
	RetiredAt       int64  `json:"retired_at"`
	ReplacedBy      int64  `json:"replaced_by"`
	LastCheckAt     int64  `json:"last_check_at"`
	LastCheckStatus string `json:"last_check_status"`
	OldTokenLive    bool   `json:"old_token_live"`
}

// fingerprintAuditAccountView reads the user (and, for a retired account,
// the token) of acc for its view. totals is canSeeSiteTotals of the reader.
func fingerprintAuditAccountView(acc *model.FpAuditAccount, totals bool) (fingerprintAuditAccountResponse, error) {
	view := fingerprintAuditAccountResponse{
		Id: acc.Id, UserId: acc.UserId, TokenId: acc.TokenId, AccountGroup: acc.AccountGroup, TokenGroup: acc.TokenGroup,
		Status: acc.Status, CreatedAt: acc.CreatedAt, RetiredAt: acc.RetiredAt, ReplacedBy: acc.ReplacedBy,
		LastCheckAt: acc.LastCheckAt, LastCheckStatus: acc.LastCheckStatus,
	}
	if acc.UserId > 0 {
		user, err := model.GetUserById(acc.UserId, false)
		switch {
		case err == nil:
			view.Username, view.Quota = user.Username, user.Quota
			if totals {
				view.UsedQuota = &user.UsedQuota
			}
		case !errors.Is(err, gorm.ErrRecordNotFound):
			return view, err
		}
	}
	if acc.Status != model.FpAuditAccountStatusActive && acc.TokenId > 0 {
		live, err := fingerprintTokenLive(acc.TokenId)
		if err != nil {
			return view, err
		}
		view.OldTokenLive = live
	}
	return view, nil
}

// fingerprintTokenLive reports whether token id still exists (not deleted).
func fingerprintTokenLive(id int) (bool, error) {
	_, err := model.GetTokenById(id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	return err == nil, err
}

// fingerprintAuditAccountViews lists every audit account, newest first.
func fingerprintAuditAccountViews(totals bool) ([]fingerprintAuditAccountResponse, error) {
	accounts, err := model.ListFpAuditAccounts()
	if err != nil {
		return nil, err
	}
	views := make([]fingerprintAuditAccountResponse, 0, len(accounts))
	for i := range accounts {
		view, err := fingerprintAuditAccountView(&accounts[i], totals)
		if err != nil {
			return nil, err
		}
		views = append(views, view)
	}
	return views, nil
}

// GetFingerprintE2EStatus answers where end-to-end audits go: the base URL
// setting, the resolved origin and policy (or why it does not resolve), the
// lab origin when one overrides the setting, the site address as a
// suggestion for the base URL, and the audit accounts.
func GetFingerprintE2EStatus(c *gin.Context) {
	s := operation_setting.GetFingerprintSetting()
	deps := fingerprint.CurrentDeps()
	accounts, err := fingerprintAuditAccountViews(canSeeSiteTotals(c))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	data := gin.H{
		"base_url":                 s.E2EBaseURL,
		"allow_private_resolution": s.E2EAllowPrivateResolution,
		"lab_override_active":      deps.E2ELabOrigin != "",
		"lab_origin":               deps.E2ELabOrigin,
		"server_address":           system_setting.ServerAddress,
		"configured":               false,
		"origin":                   "",
		"policy":                   "",
		"problem":                  nil,
		"default_token_group":      fingerprint.DefaultAuditTokenGroup(),
		"accounts":                 accounts,
	}
	target, err := fingerprint.ResolveE2ETarget(s, deps)
	var message *common.Message
	switch {
	case err == nil:
		data["configured"], data["origin"], data["policy"] = true, target.Origin, string(target.Policy)
	case errors.As(err, &message):
		data["problem"] = message
	default:
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, data)
}

// ListFingerprintAuditAccounts lists the audit accounts, active and retired.
func ListFingerprintAuditAccounts(c *gin.Context) {
	accounts, err := fingerprintAuditAccountViews(canSeeSiteTotals(c))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, accounts)
}

// fingerprintAuditAccountRequest is the body of the create and rotate
// endpoints; rotation keeps the groups of the old account.
type fingerprintAuditAccountRequest struct {
	Username   string `json:"username"`
	Group      string `json:"group"`
	TokenName  string `json:"token_name"`
	TokenGroup string `json:"token_group"`
}

// fingerprintAuditAccountParams are the operation audit parameters of an
// account action: ids and the group, never a key, password or token.
func fingerprintAuditAccountParams(acc *model.FpAuditAccount) map[string]any {
	return map[string]any{"account_id": acc.Id, "user_id": acc.UserId, "token_id": acc.TokenId, "group": acc.AccountGroup}
}

// CreateFingerprintAuditAccount provisions an audit account (an ordinary
// user and token in the group) and records the operation audit action
// fingerprint.audit_account.create.
func CreateFingerprintAuditAccount(c *gin.Context) {
	var req fingerprintAuditAccountRequest
	present, err := decodeFingerprintRequest(c, &req)
	if err != nil {
		common.ApiErrorT(c, "Invalid request parameters: {{error}}", map[string]any{"error": err.Error()})
		return
	}
	tokenGroup := fingerprint.DefaultAuditTokenGroup()
	if present["token_group"] {
		tokenGroup = req.TokenGroup
	}
	acc, err := fingerprint.ProvisionAuditAccount(c.Request.Context(), fingerprint.AuditAccountRequest{
		Username: req.Username, Group: req.Group, TokenGroup: tokenGroup, TokenName: req.TokenName,
	})
	if err != nil {
		common.ApiError(c, err)
		return
	}
	recordManageAudit(c, "fingerprint.audit_account.create", fingerprintAuditAccountParams(acc))
	answerFingerprintAuditAccount(c, acc, nil)
}

// RotateFingerprintAuditAccount replaces active account :id with a new
// user and token in the same groups, then revokes the old token; the
// operation audit action fingerprint.audit_account.rotate names the new
// account. old_token_revoked is false when the revocation failed (checking
// the old account retries it).
func RotateFingerprintAuditAccount(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	var req struct {
		Username  string `json:"username"`
		TokenName string `json:"token_name"`
	}
	if _, err := decodeFingerprintRequest(c, &req); err != nil {
		common.ApiErrorT(c, "Invalid request parameters: {{error}}", map[string]any{"error": err.Error()})
		return
	}
	acc, revokeErr, err := fingerprint.RotateAuditAccount(c.Request.Context(), id, fingerprint.AuditAccountRequest{
		Username: req.Username, TokenName: req.TokenName,
	})
	if err != nil {
		common.ApiError(c, err)
		return
	}
	recordManageAudit(c, "fingerprint.audit_account.rotate", fingerprintAuditAccountParams(acc))
	answerFingerprintAuditAccount(c, acc, revokeErr)
}

// answerFingerprintAuditAccount answers a created or rotated account with
// old_token_revoked, and revokeErr as the message when the old token is
// still live.
func answerFingerprintAuditAccount(c *gin.Context, acc *model.FpAuditAccount, revokeErr error) {
	view, err := fingerprintAuditAccountView(acc, canSeeSiteTotals(c))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	data := gin.H{"account": view, "old_token_revoked": revokeErr == nil}
	var message *common.Message
	if errors.As(revokeErr, &message) {
		common.ApiSuccessT(c, message.Key, data, message.Params)
		return
	}
	common.ApiSuccess(c, data)
}

// RetireFingerprintAuditAccount revokes the token of active account :id
// and retires it, recording fingerprint.audit_account.retire.
func RetireFingerprintAuditAccount(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	if err := fingerprint.RetireAuditAccount(c.Request.Context(), id); err != nil {
		common.ApiError(c, err)
		return
	}
	acc, err := model.GetFpAuditAccount(id)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	recordManageAudit(c, "fingerprint.audit_account.retire", fingerprintAuditAccountParams(acc))
	answerFingerprintAuditAccount(c, acc, nil)
}

// CheckFingerprintAuditAccount checks account :id now. On an active
// account it runs the health check of a run start (dx §2.5): the sealed
// key, the user and token rows, the groups, the end-to-end origin and
// GET /v1/models with the account's key; the outcome ("ok", a failure
// class or a stop reason) is stored as the account's last check. On a
// retired account whose token is still live it retries the revocation.
func CheckFingerprintAuditAccount(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	acc, err := model.GetFpAuditAccount(id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		common.ApiErrorT(c, "Audit account {{id}} was not found", map[string]any{"id": id})
		return
	}
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if acc.Status != model.FpAuditAccountStatusActive {
		checkRetiredFingerprintAuditAccount(c, acc)
		return
	}
	status, problem, models, err := checkFingerprintAuditAccount(c.Request.Context(), acc)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	now := fingerprintNow()
	if err := model.UpdateFpAuditAccountCheck(acc.Id, status, now); err != nil {
		common.ApiError(c, err)
		return
	}
	acc.LastCheckAt, acc.LastCheckStatus = now, status
	view, err := fingerprintAuditAccountView(acc, canSeeSiteTotals(c))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, gin.H{"account": view, "status": status, "problem": problem, "models_listed": models})
}

// checkFingerprintAuditAccount runs the health check of active account
// acc: the status to store, the console message of a refused build (nil
// when there is none), and how many models GET /v1/models listed. A
// database error is returned as err, with no status.
func checkFingerprintAuditAccount(ctx context.Context, acc *model.FpAuditAccount) (string, *common.Message, int, error) {
	s := operation_setting.GetFingerprintSetting()
	deps := fingerprint.CurrentDeps()
	profile := fingerprint.SelectClientProfile(fingerprint.ClientProfiles(s),
		deps.NewRand("audit_account_check", strconv.FormatInt(acc.Id, 10), strconv.FormatInt(fingerprintNow(), 10)))
	executor, _, err := fingerprint.NewAuditAccountExecutor(acc, s, deps, profile)
	if err != nil {
		var message *common.Message
		switch {
		case errors.Is(err, fingerprint.ErrAuditAccountTampered):
			errors.As(err, &message)
			return fingerprint.AuditStopAccountTampered, message, 0, nil
		case errors.Is(err, fingerprint.ErrAuditAccountKeyUnreadable):
			errors.As(err, &message)
			return fingerprint.AuditStopAccountKeyUnreadable, message, 0, nil
		case errors.As(err, &message) && message.Key == fingerprintReferenceGroupKey:
			return fingerprint.AuditStopReferenceGroupLeak, message, 0, nil
		case errors.As(err, &message):
			return fingerprint.AuditStopStopped, message, 0, nil
		}
		return "", nil, 0, err
	}
	defer executor.Close()
	models, class, err := executor.ListModels(ctx)
	if class != fingerprint.FailureNone {
		// The upstream text of the failure stays out of the response.
		return string(class), nil, 0, nil
	}
	if err != nil {
		return "", nil, 0, err
	}
	return "ok", nil, len(models), nil
}

// fingerprintReferenceGroupKey is the group check's refusal of a group that
// can use the reference group.
const fingerprintReferenceGroupKey = "Group {{group}} can use the reference group and cannot be audited"

// checkRetiredFingerprintAuditAccount retries the revocation of the token
// of retired account acc when it is still live.
func checkRetiredFingerprintAuditAccount(c *gin.Context, acc *model.FpAuditAccount) {
	live, err := fingerprintTokenLive(acc.TokenId)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if live {
		err := model.DeleteTokenById(acc.TokenId, acc.UserId)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			common.SysError(common.LogText("fingerprint audit account %d: its old token %d could not be revoked: %v", acc.Id, acc.TokenId, err))
			common.ApiErrorT(c, "The old token of audit account {{id}} could not be revoked; check that account again to retry",
				map[string]any{"id": acc.Id})
			return
		}
	}
	view, err := fingerprintAuditAccountView(acc, canSeeSiteTotals(c))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, gin.H{"account": view, "status": acc.Status, "problem": nil, "models_listed": 0})
}

// ---------------------------------------------------------------------------
// Audit runner (dr §18)
// ---------------------------------------------------------------------------

// errFingerprintAuditsDisabled refuses the routes that start audits while
// the feature is off (dr §18).
var errFingerprintAuditsDisabled = common.NewMessage("Model fingerprint audits are disabled")

// fingerprintAuditStopNote is the annotation logged on a model's latest
// state when its audits are stopped (ds §4.4), also the admin's message.
const fingerprintAuditStopNote = fingerprint.AuditStopNote

// fingerprintAuditsEnabled answers the request itself and returns false
// while audits are disabled.
func fingerprintAuditsEnabled(c *gin.Context) bool {
	if !operation_setting.GetFingerprintSetting().Enabled {
		common.ApiError(c, errFingerprintAuditsDisabled)
		return false
	}
	return true
}

// fingerprintNow is the clock of the audit package (time.Now in production).
func fingerprintNow() int64 {
	return fingerprint.CurrentDeps().Now().Unix()
}

// fingerprintAuditTargetRequest is the body of the create and update
// endpoints of an audit target. On update, a member left out keeps the
// stored value.
type fingerprintAuditTargetRequest struct {
	ModelKey   string `json:"model_key"`
	PublicName string `json:"public_name"`
	// BaselineModelKey is the model key whose baseline audits the target;
	// empty, or the model key itself, for the target's own.
	BaselineModelKey string `json:"baseline_model_key"`
	// Relay marks a site name served through relays that add their own
	// prompts.
	Relay         *bool  `json:"relay"`
	Family        string `json:"family"`
	AuditGroup    string `json:"audit_group"`
	AuditProtocol string `json:"audit_protocol"`
	AuditsPerDay  int    `json:"audits_per_day"`
	// AuditIntervalDays is 0 (the setting audit_interval_days) to 30.
	AuditIntervalDays int   `json:"audit_interval_days"`
	Enabled           *bool `json:"enabled"`
	// EnableWhenReady saves an enabled target whose baseline is not ready
	// yet disabled and pending, instead of refusing it.
	EnableWhenReady bool `json:"enable_when_ready"`
	// QuickCheck includes the name in the daily quick checks.
	QuickCheck *bool `json:"quick_check"`
}

// fingerprintAuditProtocols are the protocols an audit target may override
// the baseline's with: the public API's.
var fingerprintAuditProtocols = []string{
	string(fingerprint.ProtocolOpenAIChat), string(fingerprint.ProtocolOpenAIResponses),
	string(fingerprint.ProtocolAnthropic), string(fingerprint.ProtocolGemini),
}

// fingerprintMaxAuditsPerDay and fingerprintMaxAuditIntervalDays bound a
// target's audits_per_day and audit_interval_days as the settings
// audits_per_model_per_day and audit_interval_days are bounded.
const (
	fingerprintMaxAuditsPerDay      = 48
	fingerprintMaxAuditIntervalDays = 30
)

// ListFingerprintAuditTargets lists the audit targets with the planner's
// view of the enabled ones, whether pending ones are ready, the latest
// site-path quick check and whether the model has a logged state (one
// console snapshot, cached 10 seconds; ?fresh=1 recomputes).
func ListFingerprintAuditTargets(c *gin.Context) {
	views, err := fingerprint.AuditTargetViews(fingerprintNow(), c.Query("fresh") == "1")
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, views)
}

// CreateFingerprintAuditTarget creates an audit target. An empty public
// name becomes the model key; an enabled target must pass the checks of
// checkFingerprintAuditTarget.
func CreateFingerprintAuditTarget(c *gin.Context) {
	saveFingerprintAuditTarget(c, nil)
}

// UpdateFingerprintAuditTarget changes audit target :id. Disabling a
// target, or giving an enabled one a new model key (converting a legacy
// target), stops the audits of its model key: when that key has a public
// state, the state is annotated in the log.
func UpdateFingerprintAuditTarget(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	target, ok := loadFingerprintAuditTarget(c, id)
	if !ok {
		return
	}
	saveFingerprintAuditTarget(c, target)
}

// saveFingerprintAuditTarget creates (existing nil) or updates a target
// from the request body.
func saveFingerprintAuditTarget(c *gin.Context, existing *model.FpAuditTarget) {
	var req fingerprintAuditTargetRequest
	present, err := decodeFingerprintRequest(c, &req)
	if err != nil {
		common.ApiErrorT(c, "Invalid request parameters: {{error}}", map[string]any{"error": err.Error()})
		return
	}
	// A new site name gets the regular quick checks and no deep comparison
	// unless the request says otherwise.
	target := &model.FpAuditTarget{QuickCheck: true}
	if existing != nil {
		copied := *existing
		target = &copied
	}
	// A new target takes every member; an update only those sent.
	all := existing == nil
	if all || present["model_key"] {
		target.ModelKey = strings.TrimSpace(req.ModelKey)
	}
	if all || present["public_name"] {
		target.PublicName = strings.TrimSpace(req.PublicName)
		if target.PublicName == "" {
			target.PublicName = target.ModelKey
		}
	}
	if all || present["baseline_model_key"] {
		target.BaselineModelKey = strings.TrimSpace(req.BaselineModelKey)
	}
	if present["relay"] && req.Relay != nil {
		target.Relay = *req.Relay
	}
	if all || present["family"] {
		target.Family = strings.TrimSpace(req.Family)
	}
	if all || present["audit_group"] {
		target.AuditGroup = strings.TrimSpace(req.AuditGroup)
	}
	if all || present["audit_protocol"] {
		target.AuditProtocol = strings.TrimSpace(req.AuditProtocol)
	}
	if all || present["audits_per_day"] {
		target.AuditsPerDay = req.AuditsPerDay
	}
	if all || present["audit_interval_days"] {
		target.AuditIntervalDays = req.AuditIntervalDays
	}
	deepWasOn := existing != nil && (existing.Enabled || existing.PendingEnable)
	if present["enabled"] && req.Enabled != nil {
		target.Enabled = *req.Enabled
		// An explicit disable, like any save that ends enabled, ends the
		// wait for the baseline.
		target.PendingEnable = false
		// A relay name whose deep comparison is turned on starts at one
		// audit a day unless the request sets its frequency.
		if target.Enabled && !deepWasOn && target.Relay && target.AuditsPerDay == 0 && !present["audits_per_day"] {
			target.AuditsPerDay = fingerprint.RelayAuditsPerDay
		}
	}
	if present["quick_check"] && req.QuickCheck != nil {
		target.QuickCheck = *req.QuickCheck
	}
	// One spelling for "audited against its own key".
	if target.BaselineModelKey == target.ModelKey {
		target.BaselineModelKey = ""
	}
	if err := validateFingerprintAuditTarget(target); err != nil {
		common.ApiError(c, err)
		return
	}
	// A disabled target is never audited, so it is saved without the
	// audit checks (disabling must work whatever the baseline's state).
	// With enable_when_ready, a target whose only problem is a missing
	// baseline is saved disabled and pending instead of refused.
	waiting := false
	if target.Enabled {
		if err := checkFingerprintAuditTarget(target); err != nil {
			var message *common.Message
			if !req.EnableWhenReady || !errors.As(err, &message) || message.Key != fingerprintNoBaselineKey {
				common.ApiError(c, err)
				return
			}
			target.Enabled, target.PendingEnable, waiting = false, true, true
		} else {
			target.PendingEnable = false
		}
	}
	answer := func(data any) {
		if waiting {
			common.ApiSuccessT(c, "Saved. Audits start after the baseline is ready", data)
			return
		}
		common.ApiSuccess(c, data)
	}
	if existing == nil {
		if err := model.CreateFpAuditTarget(target); err != nil {
			common.ApiError(c, err)
			return
		}
		fingerprint.InvalidatePublicModelSummaries()
		answer(target)
		return
	}
	// A new model key is refused while the target has active runs.
	err = model.UpdateFpAuditTarget(existing.Id, map[string]any{
		"model_key": target.ModelKey, "public_name": target.PublicName, "baseline_model_key": target.BaselineModelKey,
		"relay": target.Relay, "family": target.Family, "audit_group": target.AuditGroup, "audit_protocol": target.AuditProtocol,
		"audits_per_day": target.AuditsPerDay, "audit_interval_days": target.AuditIntervalDays, "enabled": target.Enabled,
		"pending_enable": target.PendingEnable, "quick_check": target.QuickCheck,
	})
	if err != nil {
		common.ApiError(c, err)
		return
	}
	fingerprint.InvalidatePublicModelSummaries()
	saved, err := model.GetFpAuditTarget(existing.Id)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if existing.Enabled && (!saved.Enabled || saved.ModelKey != existing.ModelKey) {
		answerFingerprintAuditStop(c, existing.ModelKey, saved)
		return
	}
	answer(saved)
}

// fingerprintNoBaselineKey is the key of the readiness refusal of a target
// without an auditable baseline.
const fingerprintNoBaselineKey = "Model {{model}} has no baseline that can be audited"

// validateFingerprintAuditTarget checks the fields of a target.
func validateFingerprintAuditTarget(t *model.FpAuditTarget) error {
	names := []string{t.ModelKey, t.PublicName}
	if t.BaselineModelKey != "" {
		names = append(names, t.BaselineModelKey)
	}
	for _, name := range names {
		if name == "" || len(name) > fingerprintMaxModelKeyBytes ||
			strings.ContainsFunc(name, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
			return common.NewMessage("Model name {{model}} is invalid", map[string]any{"model": name})
		}
	}
	switch {
	case t.Family != "" && fingerprint.DefaultProviderOnly(t.Family) == nil:
		return common.NewMessage("Vendor must be openai, anthropic or google")
	case len(t.AuditGroup) > 64 || strings.ContainsFunc(t.AuditGroup, func(r rune) bool { return r < ' ' || r == 0x7f }),
		t.AuditProtocol != "" && !slices.Contains(fingerprintAuditProtocols, t.AuditProtocol):
		return common.NewMessage("Invalid parameters")
	case t.AuditsPerDay < 0 || t.AuditsPerDay > fingerprintMaxAuditsPerDay:
		return common.NewMessage("Field {{field}} must be between {{min}} and {{max}}",
			map[string]any{"field": "audits_per_day", "min": 0, "max": fingerprintMaxAuditsPerDay})
	case t.AuditIntervalDays < 0 || t.AuditIntervalDays > fingerprintMaxAuditIntervalDays:
		return common.NewMessage("Field {{field}} must be between {{min}} and {{max}}",
			map[string]any{"field": "audit_interval_days", "min": 0, "max": fingerprintMaxAuditIntervalDays})
	}
	return nil
}

// checkFingerprintAuditTarget refuses an enabled target that audits could
// not serve safely (dr §18): fingerprint.TargetReadiness on a snapshot of
// this one target, the same rules the bulk add and enable-ready apply.
func checkFingerprintAuditTarget(t *model.FpAuditTarget) error {
	errs, err := fingerprint.TargetReadiness([]model.FpAuditTarget{*t})
	if err != nil {
		return err
	}
	return errs[0]
}

// GetFingerprintTargetSuggestion answers what root needs to add or convert
// the audit target of site name ?name (1-255 bytes, as abilities store
// it), audited in group ?audit_group (at most 64 bytes; empty for the
// default group): whether it is served and auditable, the channels behind
// it with their upstream models, and the model keys whose references and
// baselines match (fingerprint.SuggestTarget). It never saves anything.
func GetFingerprintTargetSuggestion(c *gin.Context) {
	name, group := c.Query("name"), strings.TrimSpace(c.Query("audit_group"))
	if name == "" || len(name) > 255 || len(group) > 64 ||
		strings.ContainsFunc(name+group, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	suggestion, err := fingerprint.SuggestTarget(name, group, fingerprintNow())
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, suggestion)
}

// DeleteFingerprintAuditTarget deletes audit target :id unless it has
// active runs. Deleting a target whose model has a public state annotates
// that state in the log.
func DeleteFingerprintAuditTarget(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	target, ok := loadFingerprintAuditTarget(c, id)
	if !ok {
		return
	}
	if err := model.DeleteFpAuditTarget(id); err != nil {
		common.ApiError(c, err)
		return
	}
	fingerprint.InvalidatePublicModelSummaries()
	if target.Enabled {
		answerFingerprintAuditStop(c, target.ModelKey, gin.H{"id": id})
		return
	}
	common.ApiSuccessT(c, "Deleted successfully", gin.H{"id": id})
}

// answerFingerprintAuditStop answers a target disabled, re-keyed or deleted
// after its write: when the model has a public state, it first appends the
// fixed annotation to the model's latest state_change entry (ds §4.4). A
// failed annotation does not undo the write; the answer says so, and root
// can add it on the log page.
func answerFingerprintAuditStop(c *gin.Context, modelKey string, data any) {
	statuses, err := model.ListFpModelStatuses()
	if err != nil {
		common.ApiError(c, err)
		return
	}
	latest := model.FpLogIndexNone
	for _, st := range statuses {
		if st.ModelKey == modelKey {
			latest = max(latest, st.StateLogIndex)
		}
	}
	if latest < 0 {
		common.ApiSuccess(c, data)
		return
	}
	if _, err := fingerprint.AppendAnnotation(c.Request.Context(), latest, fingerprintAuditStopNote); err != nil {
		common.SysError(common.LogText("fingerprint: the stop annotation of model %s on log entry %d failed: %v", modelKey, latest, err))
		common.ApiSuccessT(c, "Audits were stopped, but the transparency log annotation failed; add it on the log page", data)
		return
	}
	common.ApiSuccessT(c, fingerprintAuditStopNote, data)
}

// loadFingerprintAuditTarget loads a target, answering the request itself
// when it cannot.
func loadFingerprintAuditTarget(c *gin.Context, id int64) (*model.FpAuditTarget, bool) {
	target, err := model.GetFpAuditTarget(id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		common.ApiErrorT(c, "Audit target {{id}} was not found", map[string]any{"id": id})
		return nil, false
	}
	if err != nil {
		common.ApiError(c, err)
		return nil, false
	}
	return target, true
}

// fingerprintAuditRequest is the body of POST /audit-targets/:id/audit:
// window_minutes for a manual audit, or eval for lab evaluation runs.
type fingerprintAuditRequest struct {
	WindowMinutes int                        `json:"window_minutes"`
	Eval          *fingerprintEvalRunRequest `json:"eval"`
}

// fingerprintEvalRunRequest asks for count evaluation runs of a scenario
// (dr §26.2), spacing_seconds apart.
type fingerprintEvalRunRequest struct {
	Scenario       string `json:"scenario"`
	Count          int    `json:"count"`
	AuditGroup     string `json:"audit_group"`
	WindowMinutes  int64  `json:"window_minutes"`
	CountBatchUse  *bool  `json:"count_batch_use"`
	SpacingSeconds int64  `json:"spacing_seconds"`
}

// StartFingerprintAudit queues a manual end-to-end audit of target :id,
// due a minute from now; on a lab instance, with eval, the evaluation runs
// instead.
func StartFingerprintAudit(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	var req fingerprintAuditRequest
	present, err := decodeFingerprintRequest(c, &req)
	if err != nil {
		common.ApiErrorT(c, "Invalid request parameters: {{error}}", map[string]any{"error": err.Error()})
		return
	}
	if !fingerprintAuditsEnabled(c) {
		return
	}
	if req.Eval == nil {
		runID, err := fingerprint.EnqueueManualAudit(id, req.WindowMinutes)
		if err != nil {
			common.ApiError(c, err)
			return
		}
		common.ApiSuccessT(c, "Audit queued", gin.H{"run_id": runID})
		return
	}
	if present["window_minutes"] || req.Eval.WindowMinutes < 0 || req.Eval.WindowMinutes > 24*60 {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	opts := fingerprint.AuditRunOptions{Scenario: req.Eval.Scenario, AuditGroup: req.Eval.AuditGroup,
		WindowSeconds: req.Eval.WindowMinutes * 60, CountBatchUse: req.Eval.CountBatchUse == nil || *req.Eval.CountBatchUse}
	runIDs, err := fingerprint.StartEvalRuns(id, opts, req.Eval.Count, req.Eval.SpacingSeconds)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccessT(c, "Audit queued", gin.H{"run_ids": runIDs})
}

// StartFingerprintConfirm queues a manual confirm audit of target :id's
// model, or joins its pending or running one (created false).
func StartFingerprintConfirm(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	var req struct{}
	if _, err := decodeFingerprintRequest(c, &req); err != nil {
		common.ApiErrorT(c, "Invalid request parameters: {{error}}", map[string]any{"error": err.Error()})
		return
	}
	if !fingerprintAuditsEnabled(c) {
		return
	}
	target, ok := loadFingerprintAuditTarget(c, id)
	if !ok {
		return
	}
	runID, created, err := fingerprint.EnqueueConfirmAudit(fingerprint.ConfirmRequest{ModelKey: target.ModelKey, Trigger: model.FpTriggerManual})
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccessT(c, "Confirm audit queued", gin.H{"run_id": runID, "created": created})
}

// fingerprintMaxDiagnosedChannels bounds the channel ids of one request.
const fingerprintMaxDiagnosedChannels = 64

// StartFingerprintChannelDiagnosis queues a manual diagnosis of target
// :id's channels ({channel_ids?}: the given candidates, else the planner's
// choice).
func StartFingerprintChannelDiagnosis(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	var req struct {
		ChannelIDs []int `json:"channel_ids"`
	}
	if _, err := decodeFingerprintRequest(c, &req); err != nil {
		common.ApiErrorT(c, "Invalid request parameters: {{error}}", map[string]any{"error": err.Error()})
		return
	}
	if len(req.ChannelIDs) > fingerprintMaxDiagnosedChannels || slices.ContainsFunc(req.ChannelIDs, func(id int) bool { return id <= 0 }) {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if !fingerprintAuditsEnabled(c) {
		return
	}
	target, ok := loadFingerprintAuditTarget(c, id)
	if !ok {
		return
	}
	runIDs, err := fingerprint.EnqueueChannelDiagnosis(fingerprint.ChannelDiagRequest{
		ModelKey: target.ModelKey, Trigger: model.FpTriggerManual, ChannelIDs: req.ChannelIDs,
	})
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccessT(c, "Channel diagnosis queued", gin.H{"run_ids": runIDs})
}

// ListFingerprintChannelDiagnosis lists the latest channel diagnosis of
// each channel of target :id's model.
func ListFingerprintChannelDiagnosis(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	diagnoses, err := fingerprint.ListChannelDiagnoses(id)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, diagnoses)
}

// fingerprintCancellableKinds are the run kinds root may cancel here.
var fingerprintCancellableKinds = []string{model.FpRunKindE2E, model.FpRunKindConfirm, model.FpRunKindChannel, model.FpRunKindDrift}

// CancelFingerprintRun cancels audit run :id while it is pending or
// running. A run that already sent a probe is finalized by its next tick
// and logged INCONCLUSIVE with abort reason cancelled.
func CancelFingerprintRun(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	run, ok := loadFingerprintRun(c, id)
	if !ok {
		return
	}
	if !slices.Contains(fingerprintCancellableKinds, run.Kind) {
		common.ApiErrorT(c, "Fingerprint run {{id}} is not an audit run", map[string]any{"id": id})
		return
	}
	cancelled, err := model.CancelFpRun(id, fingerprint.AuditStopCancelled)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if !cancelled {
		common.ApiErrorT(c, "Fingerprint run {{id}} has already finished", map[string]any{"id": id})
		return
	}
	common.ApiSuccessT(c, "Cancellation requested", gin.H{"run_id": id, "status": model.FpRunStatusCancelled})
}

// fingerprintRunRequestResponse is a request row of a run with its site
// request id, for a manual lookup by root (the model struct hides it).
type fingerprintRunRequestResponse struct {
	model.FpRunRequest
	SiteRequestId string `json:"site_request_id"`
}

// ListFingerprintRunRequests lists the request rows of run :id: due times,
// states and charges, never a probe or answer text.
func ListFingerprintRunRequests(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	if _, ok := loadFingerprintRun(c, id); !ok {
		return
	}
	rows, err := model.ListFpRunRequests(id)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	items := make([]fingerprintRunRequestResponse, len(rows))
	for i, r := range rows {
		items[i] = fingerprintRunRequestResponse{FpRunRequest: r, SiteRequestId: r.SiteRequestId}
	}
	common.ApiSuccess(c, items)
}

// fingerprintModelStatusResponse is a model's state on one path, its JSON
// columns passed through as JSON.
type fingerprintModelStatusResponse struct {
	model.FpModelStatus
	PurityFlags common.RawMessage `json:"purity_flags"`
	MixEstimate common.RawMessage `json:"mix_estimate"`
	Attribution common.RawMessage `json:"attribution"`
	Layers      common.RawMessage `json:"layers"`
	Notes       common.RawMessage `json:"notes"`
}

// ListFingerprintModelStatus lists every model's state on each path, with
// its reason, open review, e-value and alarm.
func ListFingerprintModelStatus(c *gin.Context) {
	statuses, err := model.ListFpModelStatuses()
	if err != nil {
		common.ApiError(c, err)
		return
	}
	items := make([]fingerprintModelStatusResponse, len(statuses))
	for i, st := range statuses {
		items[i] = fingerprintModelStatusResponse{FpModelStatus: st,
			PurityFlags: fingerprintStoredJSON(st.PurityFlags), MixEstimate: fingerprintStoredJSON(st.MixEstimate),
			Attribution: fingerprintStoredJSON(st.Attribution), Layers: fingerprintStoredJSON(st.Layers),
			Notes: fingerprintStoredJSON(st.Notes)}
	}
	common.ApiSuccess(c, items)
}

// fingerprintIncidentResponse is an incident with its JSON columns passed
// through as JSON.
type fingerprintIncidentResponse struct {
	model.FpIncident
	TriggerRunIds common.RawMessage `json:"trigger_run_ids"`
	Actions       common.RawMessage `json:"actions"`
	LogIndexes    common.RawMessage `json:"log_indexes"`
}

func fingerprintIncidentView(inc *model.FpIncident) fingerprintIncidentResponse {
	return fingerprintIncidentResponse{FpIncident: *inc, TriggerRunIds: fingerprintStoredJSON(inc.TriggerRunIds),
		Actions: fingerprintStoredJSON(string(inc.Actions)), LogIndexes: fingerprintStoredJSON(inc.LogIndexes)}
}

// ListFingerprintIncidents pages through the incidents, newest first
// (?model_key=, exact).
func ListFingerprintIncidents(c *gin.Context) {
	modelKey := c.Query("model_key")
	if len(modelKey) > fingerprintMaxModelKeyBytes {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	pageInfo := logPageQuery(c)
	incidents, total, err := model.ListFpIncidents(modelKey, pageInfo.GetStartIdx(), pageInfo.GetPageSize())
	if err != nil {
		common.ApiError(c, err)
		return
	}
	items := make([]fingerprintIncidentResponse, len(incidents))
	for i := range incidents {
		items[i] = fingerprintIncidentView(&incidents[i])
	}
	pageInfo.SetTotal(int(total))
	pageInfo.SetItems(items)
	common.ApiSuccess(c, pageInfo)
}

// GetFingerprintIncident answers incident :id with its actions and log
// indexes.
func GetFingerprintIncident(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	answerFingerprintIncident(c, id)
}

// answerFingerprintIncident answers incident id, or that it was not found.
func answerFingerprintIncident(c *gin.Context, id int64) {
	inc, err := model.GetFpIncident(id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		common.ApiErrorT(c, "Incident {{id}} was not found", map[string]any{"id": id})
		return
	}
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, fingerprintIncidentView(inc))
}

// AddFingerprintIncidentAction records root's action on incident :id
// ({action, note}); the note is public and must pass the public-note
// check. After genesis the action is logged as an incident entry.
func AddFingerprintIncidentAction(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	var req struct {
		Action string `json:"action"`
		Note   string `json:"note"`
	}
	if _, err := decodeFingerprintRequest(c, &req); err != nil {
		common.ApiErrorT(c, "Invalid request parameters: {{error}}", map[string]any{"error": err.Error()})
		return
	}
	if err := fingerprint.AddIncidentAction(c.Request.Context(), id, req.Action, req.Note, fingerprintNow()); err != nil {
		common.ApiError(c, err)
		return
	}
	answerFingerprintIncident(c, id)
}

// ResolveFingerprintIncident marks incident :id handled ({note?}, public)
// and refreshes its model's state.
func ResolveFingerprintIncident(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	var req struct {
		Note string `json:"note"`
	}
	if _, err := decodeFingerprintRequest(c, &req); err != nil {
		common.ApiErrorT(c, "Invalid request parameters: {{error}}", map[string]any{"error": err.Error()})
		return
	}
	if err := fingerprint.ResolveIncident(c.Request.Context(), id, req.Note, fingerprintNow()); err != nil {
		common.ApiError(c, err)
		return
	}
	answerFingerprintIncident(c, id)
}

// Bounds of GET /budget?days=.
const (
	fingerprintBudgetDefaultDays = 7
	fingerprintBudgetMaxDays     = 60
)

// GetFingerprintBudget answers the budget ledger of the last days (?days=,
// 1 to 60, today included), the caps in force with their unit, and per
// enabled audit target the expected cost of one audit on both sides and
// of its scheduled audits a day, to size the caps with.
func GetFingerprintBudget(c *gin.Context) {
	days := fingerprintBudgetDefaultDays
	if text := c.Query("days"); text != "" {
		n, err := strconv.Atoi(text)
		if err != nil || n < 1 || n > fingerprintBudgetMaxDays {
			common.ApiErrorT(c, "Invalid parameters")
			return
		}
		days = n
	}
	today := fingerprint.BudgetDayStart(fingerprintNow())
	from := today - int64(days-1)*86400
	rows, err := model.ListFpBudgetDays(from, today)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	targets, err := fingerprint.TargetBudgetsAt(fingerprintNow(), c.Query("fresh") == "1")
	if err != nil {
		common.ApiError(c, err)
		return
	}
	caps := fingerprint.CurrentBudgetCaps(operation_setting.GetFingerprintSetting())
	common.ApiSuccess(c, gin.H{
		"today": today,
		"from":  from,
		"days":  rows,
		"unit":  caps.Unit,
		"caps": gin.H{"e2e_tokens": caps.E2E.Tokens, "reference_tokens": caps.Reference.Tokens,
			"e2e_usd": caps.E2E.USD, "reference_usd": caps.Reference.USD,
			"quick_usd": caps.Quick.USD, "quick_tokens": caps.Quick.Tokens},
		"targets": targets,
	})
}

// StartFingerprintDriftCheck queues a drift check of baseline :id now, or
// answers its pending or running one (created false).
func StartFingerprintDriftCheck(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	if !fingerprintAuditsEnabled(c) {
		return
	}
	runID, created, err := fingerprint.EnqueueDriftCheck(id)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccessT(c, "Drift check queued", gin.H{"run_id": runID, "created": created})
}

// DeriveFingerprintBaselineFC derives from baseline :id the baseline that
// counts empty FC answers as invalid (deployment step 2, before genesis).
// No upstream request is made.
func DeriveFingerprintBaselineFC(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	baselineID, err := fingerprint.DeriveBaselineFCEmptyInvalid(c.Request.Context(), id)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, gin.H{"baseline_id": baselineID, "derived_from": id})
}

// fingerprintLineupPoolRequest is the body of the LINEUP pool endpoints;
// options left zero take the settings.
type fingerprintLineupPoolRequest struct {
	PlanHash string                        `json:"plan_hash"`
	Options  fingerprint.LineupPoolOptions `json:"options"`
}

// PlanFingerprintLineupPool estimates the LINEUP pool generation of
// reference :id without calling any upstream.
func PlanFingerprintLineupPool(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	var req struct {
		Options fingerprint.LineupPoolOptions `json:"options"`
	}
	if _, err := decodeFingerprintRequest(c, &req); err != nil {
		common.ApiErrorT(c, "Invalid request parameters: {{error}}", map[string]any{"error": err.Error()})
		return
	}
	ref, ok := loadFingerprintReference(c, id)
	if !ok {
		return
	}
	plan, err := fingerprint.PlanLineupPool(ref, req.Options, nil)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, plan)
}

// StartFingerprintLineupPool confirms a LINEUP pool plan: it recomputes
// the plan, refuses on a hash mismatch, creates the lineup_pool run and
// queues it on the fingerprint_register task (one registration at a time).
func StartFingerprintLineupPool(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	var req fingerprintLineupPoolRequest
	if _, err := decodeFingerprintRequest(c, &req); err != nil {
		common.ApiErrorT(c, "Invalid request parameters: {{error}}", map[string]any{"error": err.Error()})
		return
	}
	if !fingerprintPlanHashValid(req.PlanHash) {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if !fingerprintAuditsEnabled(c) {
		return
	}
	active, err := model.GetActiveSystemTask(model.SystemTaskTypeFingerprintRegister)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if active != nil {
		common.ApiError(c, errFingerprintRegistrationRunning)
		return
	}
	ref, ok := loadFingerprintReference(c, id)
	if !ok {
		return
	}
	plan, err := fingerprint.PlanLineupPool(ref, req.Options, nil)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if plan.Hash != req.PlanHash {
		common.ApiErrorStatus(c, http.StatusOK, common.NewMessage("The estimate has changed, please review it again"), gin.H{"data": plan})
		return
	}
	run, err := fingerprint.NewLineupPoolRun(ref, plan)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if err := model.CreateFpRun(run); err != nil {
		common.ApiError(c, err)
		return
	}
	// The task payload copies the registration options the run stores
	// (NewLineupPoolRun).
	task, ok := enqueueFingerprintRegistration(c, run, plan.Hash,
		fingerprint.RegistrationOptions{Layers: []string{fingerprint.LayerLineup}, KBFDomains: []string{}, MaxUSD: plan.MaxUSD})
	if !ok {
		return
	}
	common.ApiSuccess(c, gin.H{"run_id": run.Id, "task_id": task.TaskID, "status": task.Status, "plan": plan})
}

// fingerprintPlanHashValid reports whether text is a plan hash: a
// lower-case hex SHA-256.
func fingerprintPlanHashValid(text string) bool {
	_, err := hex.DecodeString(text)
	return err == nil && len(text) == 64 && strings.ToLower(text) == text
}

// fingerprintMaxBatchIDBytes bounds a batch id in a path.
const fingerprintMaxBatchIDBytes = 64

// fingerprintBatchID reads the :batch_id path parameter, answering the
// request itself when it is empty or too long.
func fingerprintBatchID(c *gin.Context) (string, bool) {
	batchID := c.Param("batch_id")
	if batchID == "" || len(batchID) > fingerprintMaxBatchIDBytes {
		common.ApiErrorT(c, "Invalid parameters")
		return "", false
	}
	return batchID, true
}

// GetFingerprintBatchReview answers the draft LINEUP batch :batch_id with
// its decrypted sessions for root's spot check. Root browser session only;
// never cached.
func GetFingerprintBatchReview(c *gin.Context) {
	batchID, ok := fingerprintBatchID(c)
	if !ok {
		return
	}
	c.Header("Cache-Control", "no-store")
	review, err := fingerprint.GetLineupReview(batchID)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, review)
}

// ReviewFingerprintBatch applies root's decision on the draft LINEUP batch
// :batch_id ({approve} or {drop: [session ids]}); a drop rebuilds the
// batch without those sessions under a new id, which needs its own review.
func ReviewFingerprintBatch(c *gin.Context) {
	batchID, ok := fingerprintBatchID(c)
	if !ok {
		return
	}
	var decision fingerprint.LineupReviewDecision
	if _, err := decodeFingerprintRequest(c, &decision); err != nil {
		common.ApiErrorT(c, "Invalid request parameters: {{error}}", map[string]any{"error": err.Error()})
		return
	}
	c.Header("Cache-Control", "no-store")
	rebuilt, err := fingerprint.ReviewLineupBatch(batchID, decision, c.GetInt("id"))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, gin.H{"batch_id": batchID, "approved": decision.Approve, "rebuilt_batch_id": rebuilt})
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// decodeFingerprintRequest reads the JSON object body of a request into v
// (a pointer to a struct) and returns the names of the members it carried.
// A member v does not declare is refused, also inside the objects of its
// struct fields, so that a misspelt member (an "api-key" meant as
// "api_key") cannot be silently ignored. An empty body is an empty object.
func decodeFingerprintRequest(c *gin.Context, v any) (map[string]bool, error) {
	return decodeFingerprintRequestLimit(c, v, fingerprintMaxBodyBytes)
}

// decodeFingerprintRequestLimit is decodeFingerprintRequest with a body
// limit of limit bytes (the bulk add's 256 KiB).
func decodeFingerprintRequestLimit(c *gin.Context, v any, limit int) (map[string]bool, error) {
	data, err := io.ReadAll(io.LimitReader(c.Request.Body, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, fmt.Errorf("the request body is larger than %d bytes", limit)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		data = []byte("{}")
	}
	present, err := checkFingerprintMembers(data, reflect.TypeOf(v).Elem(), "")
	if err != nil {
		return nil, err
	}
	if err := common.Unmarshal(data, v); err != nil {
		return nil, err
	}
	return present, nil
}

// checkFingerprintMembers checks that the JSON object data has only members
// that struct type t declares (by json tag), recursing into the members
// whose field is a struct, and returns the names it found. path prefixes
// the names in errors.
func checkFingerprintMembers(data []byte, t reflect.Type, path string) (map[string]bool, error) {
	if common.GetJsonType(data) != "object" {
		return nil, fmt.Errorf("%s must be a JSON object", cmp.Or(strings.TrimSuffix(path, "."), "the request body"))
	}
	var members map[string]common.RawMessage
	if err := common.Unmarshal(data, &members); err != nil {
		return nil, err
	}
	fields := make(map[string]reflect.Type, t.NumField())
	for i := range t.NumField() {
		field := t.Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if !field.IsExported() || name == "-" {
			continue
		}
		fields[cmp.Or(name, field.Name)] = field.Type
	}
	present := make(map[string]bool, len(members))
	for name, raw := range members {
		fieldType, ok := fields[name]
		if !ok {
			return nil, fmt.Errorf("unknown field %q", path+name)
		}
		present[name] = true
		if fieldType.Kind() == reflect.Pointer {
			fieldType = fieldType.Elem()
		}
		if fieldType.Kind() == reflect.Struct && common.GetJsonType(raw) != "null" {
			if _, err := checkFingerprintMembers(raw, fieldType, path+name+"."); err != nil {
				return nil, err
			}
		}
	}
	return present, nil
}

// fingerprintPathID parses the :id path parameter, answering "Invalid ID"
// itself when it is not a positive integer.
func fingerprintPathID(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		common.ApiErrorT(c, "Invalid ID")
		return 0, false
	}
	return id, true
}

// fingerprintQueryID parses an optional id query parameter: 0 when absent,
// false when it is not a positive integer.
func fingerprintQueryID(c *gin.Context, name string) (int64, bool) {
	text := c.Query(name)
	if text == "" {
		return 0, true
	}
	id, err := strconv.ParseInt(text, 10, 64)
	return id, err == nil && id > 0
}

// loadFingerprintReference loads a reference, answering the request itself
// when it cannot.
func loadFingerprintReference(c *gin.Context, id int64) (*model.FpReference, bool) {
	ref, err := model.GetFpReference(id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		common.ApiErrorT(c, "Fingerprint reference not found")
		return nil, false
	}
	if err != nil {
		common.ApiError(c, err)
		return nil, false
	}
	return ref, true
}

// loadFingerprintRun loads a run, answering the request itself when it
// cannot.
func loadFingerprintRun(c *gin.Context, id int64) (*model.FpRun, bool) {
	run, err := model.GetFpRun(id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		common.ApiErrorT(c, "Fingerprint run not found")
		return nil, false
	}
	if err != nil {
		common.ApiError(c, err)
		return nil, false
	}
	return run, true
}

// fingerprintDiscriminatorIDs checks the discriminator list of reference
// selfID (0 for a new reference): existing references other than itself,
// at most fingerprintMaxDiscriminators, duplicates dropped in order.
func fingerprintDiscriminatorIDs(selfID int64, requested []int64) ([]int64, error) {
	ids := make([]int64, 0, len(requested))
	for _, id := range requested {
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if len(ids) > fingerprintMaxDiscriminators {
		return nil, common.NewMessage("A reference can have at most {{max}} discriminators",
			map[string]any{"max": fingerprintMaxDiscriminators})
	}
	if selfID != 0 && slices.Contains(ids, selfID) {
		return nil, common.NewMessage("A reference cannot be its own discriminator")
	}
	rows, err := model.GetFpReferencesByIDs(ids)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if !slices.ContainsFunc(rows, func(r model.FpReference) bool { return r.Id == id }) {
			return nil, common.NewMessage("Discriminator reference {{id}} does not exist", map[string]any{"id": id})
		}
	}
	return ids, nil
}

// fingerprintReferenceChannelTypes is the channel type a reference of each
// source type and vendor may borrow (spec §5.5): the vendor's native
// channel for an official source, an OpenRouter channel for a router source.
var fingerprintReferenceChannelTypes = map[string]map[string]int{
	fingerprint.SourceTypeOfficial: {
		fingerprint.VendorOpenAI:    constant.ChannelTypeOpenAI,
		fingerprint.VendorAnthropic: constant.ChannelTypeAnthropic,
		fingerprint.VendorGoogle:    constant.ChannelTypeGemini,
	},
	fingerprint.SourceTypeOpenRouter: {
		fingerprint.VendorOpenAI:    constant.ChannelTypeOpenRouter,
		fingerprint.VendorAnthropic: constant.ChannelTypeOpenRouter,
		fingerprint.VendorGoogle:    constant.ChannelTypeOpenRouter,
	},
}

// checkFingerprintReferenceChannel checks the channel a reference borrows:
// it exists, has the source's channel type, and yields a valid direct
// source (enabled, with an enabled key, on the source's own host).
func checkFingerprintReferenceChannel(ref *model.FpReference) error {
	if ref.ChannelId < 0 {
		return common.NewMessage("Reference channel {{id}} was not found", map[string]any{"id": ref.ChannelId})
	}
	channel, err := model.GetChannelById(ref.ChannelId, false)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return common.NewMessage("Reference channel {{id}} was not found", map[string]any{"id": ref.ChannelId})
	}
	if err != nil {
		return err
	}
	want := fingerprintReferenceChannelTypes[ref.SourceType][ref.Vendor]
	if channel.Type != want {
		return common.NewMessage("Reference channel {{id}} must be a {{type}} channel",
			map[string]any{"id": ref.ChannelId, "type": constant.GetChannelTypeName(want)})
	}
	_, err = fingerprint.ReferenceDirectConfig(ref)
	return err
}

// fingerprintStoredJSON passes a stored JSON column through to a response:
// null when it is empty or not valid JSON.
func fingerprintStoredJSON(text string) common.RawMessage {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	var value any
	if err := common.UnmarshalJsonStr(text, &value); err != nil {
		return nil
	}
	return common.RawMessage(text)
}

func fingerprintReferenceView(ref *model.FpReference, stored map[string]bool) fingerprintReferenceResponse {
	view := fingerprintReferenceResponse{
		KeySource:        fingerprint.ReferenceKeySource(ref, stored),
		Id:               ref.Id,
		ModelKey:         ref.ModelKey,
		SourceType:       ref.SourceType,
		Vendor:           ref.Vendor,
		Protocol:         ref.Protocol,
		ChannelId:        ref.ChannelId,
		BaseURL:          ref.BaseURL,
		HasAPIKey:        ref.APIKeyEnc != "",
		ProviderOnly:     []string{},
		PriceInputPerM:   ref.PriceInputPerM,
		PriceOutputPerM:  ref.PriceOutputPerM,
		Role:             ref.Role,
		DiscriminatorIds: []int64{},
		Enabled:          ref.Enabled,
		CreatedAt:        ref.CreatedAt,
		UpdatedAt:        ref.UpdatedAt,
	}
	if providers, err := ref.GetProviderOnly(); err == nil && providers != nil {
		view.ProviderOnly = providers
	}
	if ids, err := ref.GetDiscriminatorIDs(); err == nil && ids != nil {
		view.DiscriminatorIds = ids
	}
	// The profile the registration uses; nil when the stored one is invalid.
	if profile, err := fingerprint.ReferenceProfileOf(ref); err == nil {
		view.ParamsProfile = &profile
	}
	return view
}

func fingerprintRunView(run *model.FpRun) fingerprintRunResponse {
	return fingerprintRunResponse{
		Id:             run.Id,
		Kind:           run.Kind,
		Path:           run.Path,
		ModelKey:       run.ModelKey,
		ReferenceId:    run.ReferenceId,
		RunnerId:       run.RunnerId,
		TargetHost:     run.TargetHost,
		UserId:         run.UserId,
		MethodVersion:  run.MethodVersion,
		BaselineId:     run.BaselineId,
		BatchIds:       fingerprintStoredJSON(string(run.BatchIds)),
		AuditTargetId:  run.AuditTargetId,
		TriggerKind:    run.TriggerKind,
		TriggerRef:     run.TriggerRef,
		ConfirmOf:      run.ConfirmOf,
		CreatedAt:      run.CreatedAt,
		ScheduledAt:    run.ScheduledAt,
		StartedAt:      run.StartedAt,
		FinishedAt:     run.FinishedAt,
		Status:         run.Status,
		Result:         run.Result,
		DecisionReason: run.DecisionReason,
		PAudit:         run.PAudit,
		PurityFlags:    fingerprintStoredJSON(run.PurityFlags),
		Attribution:    fingerprintStoredJSON(run.Attribution),
		MixEstimate:    fingerprintStoredJSON(run.MixEstimate),
		ProbesSent:     run.ProbesSent,
		TokensUsed:     run.TokensUsed,
		CostEstimate:   run.CostEstimate,
		Progress:       fingerprintStoredJSON(run.Progress),
		Error:          run.Error,
		LogIndex:       run.LogIndex,
	}
}

func fingerprintBaselineView(b *model.FpBaseline) fingerprintBaselineResponse {
	return fingerprintBaselineResponse{
		Id:                b.Id,
		ReferenceId:       b.ReferenceId,
		ModelKey:          b.ModelKey,
		SourceType:        b.SourceType,
		MethodVersion:     b.MethodVersion,
		CapturedAt:        b.CapturedAt,
		SampleCount:       b.SampleCount,
		Status:            b.Status,
		RegistrationRunId: b.RegistrationRunId,
		CreatedAt:         b.CreatedAt,
		LogIndex:          b.LogIndex,
	}
}

func fingerprintMethodView(v *model.FpMethodVersion) fingerprintMethodResponse {
	return fingerprintMethodResponse{
		Id:          v.Id,
		Version:     v.Version,
		SuiteHash:   v.SuiteHash,
		Status:      v.Status,
		ActivatedAt: v.ActivatedAt,
		CreatedAt:   v.CreatedAt,
		LogIndex:    v.LogIndex,
		Thresholds:  fingerprintStoredJSON(v.Thresholds),
		Definition:  fingerprintStoredJSON(string(v.Definition)),
	}
}
