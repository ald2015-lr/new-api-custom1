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

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// Admin endpoints of the model fingerprint audit (root only, under
// /api/fingerprints/admin): reference sources, baseline registration and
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
	Reasoning        *bool   `json:"reasoning"`
	PriceInputPerM   float64 `json:"price_input_per_m"`
	PriceOutputPerM  float64 `json:"price_output_per_m"`
	Role             string  `json:"role"`
	DiscriminatorIds []int64 `json:"discriminator_ids"`
	Enabled          *bool   `json:"enabled"`
}

// fingerprintReferenceResponse is a reference as the console sees it: the
// stored key is never returned, only whether there is one.
type fingerprintReferenceResponse struct {
	Id               int64                         `json:"id"`
	ModelKey         string                        `json:"model_key"`
	SourceType       string                        `json:"source_type"`
	Vendor           string                        `json:"vendor"`
	Protocol         string                        `json:"protocol"`
	ChannelId        int                           `json:"channel_id"`
	BaseURL          string                        `json:"base_url"`
	HasAPIKey        bool                          `json:"has_api_key"`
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

// fingerprintRunResponse is a run without its layer results, which for a
// registration hold the sealed working state (secret probe content), and
// without its channel id.
type fingerprintRunResponse struct {
	Id            int64                     `json:"id"`
	Kind          string                    `json:"kind"`
	Path          string                    `json:"path"`
	ModelKey      string                    `json:"model_key"`
	ReferenceId   int64                     `json:"reference_id"`
	RunnerId      string                    `json:"runner_id"`
	TargetHost    string                    `json:"target_host"`
	UserId        int                       `json:"user_id"`
	MethodVersion string                    `json:"method_version"`
	BaselineId    int64                     `json:"baseline_id"`
	BatchIds      common.RawMessage         `json:"batch_ids"`
	CreatedAt     int64                     `json:"created_at"`
	StartedAt     int64                     `json:"started_at"`
	FinishedAt    int64                     `json:"finished_at"`
	Status        string                    `json:"status"`
	Result        string                    `json:"result"`
	PAudit        float64                   `json:"p_audit"`
	PurityFlags   common.RawMessage         `json:"purity_flags"`
	Attribution   common.RawMessage         `json:"attribution"`
	MixEstimate   common.RawMessage         `json:"mix_estimate"`
	TokensUsed    int64                     `json:"tokens_used"`
	CostEstimate  float64                   `json:"cost_estimate"`
	Progress      common.RawMessage         `json:"progress"`
	Error         string                    `json:"error"`
	LogIndex      int64                     `json:"log_index"`
	Task          *model.SystemTaskResponse `json:"task,omitempty"`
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
	items := make([]fingerprintReferenceResponse, len(refs))
	for i := range refs {
		items[i] = fingerprintReferenceView(&refs[i])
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
	if ref.ModelKey == "" || len(ref.ModelKey) > fingerprintMaxModelKeyBytes ||
		strings.ContainsFunc(ref.ModelKey, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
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
	// Written so that NaN fails the range check.
	if !(ref.PriceInputPerM >= 0 && ref.PriceInputPerM <= fingerprintMaxTokenPriceUSD) ||
		!(ref.PriceOutputPerM >= 0 && ref.PriceOutputPerM <= fingerprintMaxTokenPriceUSD) {
		common.ApiErrorT(c, "Token prices must be between {{min}} and {{max}} USD per million tokens",
			map[string]any{"min": 0, "max": fingerprintMaxTokenPriceUSD})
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
	// gets the default of its source.
	var profile *fingerprint.ReferenceProfile
	if text := common.JsonRawMessageToString(req.ParamsProfile); text != "" {
		parsed, err := fingerprint.ParseReferenceProfile(text)
		if err != nil {
			common.ApiError(c, err)
			return
		}
		profile = &parsed
	} else if creating || req.Reasoning != nil {
		defaults := fingerprint.DefaultReferenceProfile(ref.Vendor, ref.SourceType, req.Reasoning == nil || *req.Reasoning)
		profile = &defaults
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
	if ref.ChannelId != 0 {
		if apiKey != "" || (present["base_url"] && baseURL != "") {
			common.ApiErrorT(c, "A reference that uses a channel takes its base URL and API key from the channel")
			return
		}
		ref.BaseURL, ref.APIKeyEnc = "", ""
		if err := checkFingerprintReferenceChannel(ref); err != nil {
			common.ApiError(c, err)
			return
		}
	} else {
		if present["base_url"] {
			ref.BaseURL = baseURL
		}
		plainKey := apiKey
		if plainKey == "" && ref.APIKeyEnc != "" {
			stored, err := fingerprint.Open(ref.APIKeyEnc)
			if err != nil {
				common.ApiError(c, err)
				return
			}
			plainKey = string(stored)
		}
		err := fingerprint.ValidateDirectConfig(fingerprint.DirectConfig{
			SourceType:   ref.SourceType,
			Vendor:       ref.Vendor,
			BaseURL:      ref.BaseURL,
			APIKey:       plainKey,
			ProviderOnly: providers,
		})
		if err != nil {
			common.ApiError(c, err)
			return
		}
		// A valid base URL can only name the source's own origin, which is
		// what the executor calls; store it in one spelling.
		ref.BaseURL = fingerprint.DefaultBaseURL(ref.SourceType, ref.Vendor)
		if apiKey != "" {
			if ref.APIKeyEnc, err = fingerprint.Seal([]byte(apiKey)); err != nil {
				common.ApiError(c, err)
				return
			}
		}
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
	common.ApiSuccessT(c, "Saved successfully", fingerprintReferenceView(ref))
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
		common.ApiErrorStatus(c, http.StatusOK, common.NewMessage("The estimate has changed, please review it again"), gin.H{"data": plan})
		return
	}
	run, err := fingerprint.NewRegistrationRun(ref, plan)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if err := model.CreateFpRun(run); err != nil {
		common.ApiError(c, err)
		return
	}
	task, ok := enqueueFingerprintRegistration(c, run, plan.Hash, plan.Options)
	if !ok {
		return
	}
	common.ApiSuccessT(c, "Baseline registration started in the background", gin.H{
		"run_id":  run.Id,
		"task_id": task.TaskID,
		"status":  task.Status,
		"plan":    plan,
	})
}

// ResumeFingerprintRegistration queues an unfinished registration run again:
// one that failed or was cancelled, or one whose node stopped while it ran.
// The run resumes after its last committed step, and refuses to start if
// anything its confirmed plan depends on changed since.
func ResumeFingerprintRegistration(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	run, ok := loadFingerprintRun(c, id)
	if !ok {
		return
	}
	if run.Kind != model.FpRunKindBaseline {
		common.ApiErrorT(c, "Fingerprint run {{id}} is not a baseline registration", map[string]any{"id": run.Id})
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
	common.ApiSuccessT(c, "Baseline registration started in the background", gin.H{
		"run_id":  run.Id,
		"task_id": task.TaskID,
		"status":  task.Status,
	})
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
// run and answers the request itself when that fails. A run whose task could
// not be queued is closed with the reason, so it never counts as running.
func enqueueFingerprintRegistration(c *gin.Context, run *model.FpRun, planHash string, opts fingerprint.RegistrationOptions) (*model.SystemTask, bool) {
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
		common.ApiError(c, err)
		return nil, false
	}
	if !created {
		// Another registration was queued in between.
		if run.Status == model.FpRunStatusPending {
			closeFingerprintRun(run.Id, model.FpRunStatusCancelled, errFingerprintRegistrationRunning.Error())
		}
		common.ApiError(c, errFingerprintRegistrationRunning)
		return nil, false
	}
	return task, true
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
			enabled: func() bool {
				initialized, err := fingerprint.LogInitialized()
				if err != nil {
					common.SysError(common.LogText("fingerprint task schedule query %s failed: %v", taskType, err))
				}
				return initialized
			},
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
	var groups []string
	for usable := range service.GetUserUsableGroups(group) {
		if usable == "auto" {
			groups = append(groups, service.GetUserAutoGroup(group)...)
		} else {
			groups = append(groups, usable)
		}
	}
	groups = slices.DeleteFunc(groups, func(g string) bool { return g == fingerprint.ReferenceGroup })
	if len(groups) == 0 {
		return nil, nil
	}
	names := []string{publicModel}
	if routing := ratio_setting.RoutingMatchModelName(publicModel); routing != "" && routing != publicModel {
		names = append(names, routing)
	}
	var abilities []model.Ability
	if err := model.DB.Where(map[string]any{"group": groups, "model": names, "enabled": true}).Find(&abilities).Error; err != nil {
		return nil, err
	}
	if len(abilities) == 0 {
		return nil, nil
	}
	ids := make([]int, 0, len(abilities))
	for _, a := range abilities {
		ids = append(ids, a.ChannelId)
	}
	channels, err := model.GetChannelsByIds(ids)
	if err != nil {
		return nil, err
	}
	usable := make(map[int]int, len(channels))
	for _, ch := range channels {
		if ch.Status == common.ChannelStatusEnabled && !slices.Contains(ch.GetGroups(), fingerprint.ReferenceGroup) {
			usable[ch.Id] = ch.Type
		}
	}
	var candidates []fingerprint.ChannelCandidate
	for _, a := range abilities {
		channelType, ok := usable[a.ChannelId]
		if !ok {
			continue
		}
		candidate := fingerprint.ChannelCandidate{ID: a.ChannelId, Type: channelType, Weight: a.Weight}
		if a.Priority != nil {
			candidate.Priority = int(*a.Priority)
		}
		candidates = append(candidates, candidate)
	}
	return candidates, nil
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

// ListFingerprintRuns pages through the runs, newest first (?kind=).
func ListFingerprintRuns(c *gin.Context) {
	kind := c.Query("kind")
	if len(kind) > 16 || strings.ContainsFunc(kind, func(r rune) bool { return (r < 'a' || r > 'z') && r != '_' }) {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	pageInfo := logPageQuery(c)
	runs, total, err := model.ListFpRuns(kind, pageInfo.GetStartIdx(), pageInfo.GetPageSize())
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
// task while that is queued or running.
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
	if run.Kind == model.FpRunKindBaseline {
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
		// fingerprint.ActivateMethod makes the same comparison.
		current := fingerprint.CurrentMethodDefinition(nil)
		current.Version = activeVersion
		canonical, err := fingerprint.CanonicalJSON(current)
		if err != nil {
			common.ApiError(c, err)
			return
		}
		settingsChanged = !bytes.Equal(canonical, []byte(versions[i].Definition))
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
// Helpers
// ---------------------------------------------------------------------------

// decodeFingerprintRequest reads the JSON object body of a request into v
// (a pointer to a struct) and returns the names of the members it carried.
// A member v does not declare is refused, also inside the objects of its
// struct fields, so that a misspelt member (an "api-key" meant as
// "api_key") cannot be silently ignored. An empty body is an empty object.
func decodeFingerprintRequest(c *gin.Context, v any) (map[string]bool, error) {
	data, err := io.ReadAll(io.LimitReader(c.Request.Body, fingerprintMaxBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > fingerprintMaxBodyBytes {
		return nil, fmt.Errorf("the request body is larger than %d bytes", fingerprintMaxBodyBytes)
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

func fingerprintReferenceView(ref *model.FpReference) fingerprintReferenceResponse {
	view := fingerprintReferenceResponse{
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
		Id:            run.Id,
		Kind:          run.Kind,
		Path:          run.Path,
		ModelKey:      run.ModelKey,
		ReferenceId:   run.ReferenceId,
		RunnerId:      run.RunnerId,
		TargetHost:    run.TargetHost,
		UserId:        run.UserId,
		MethodVersion: run.MethodVersion,
		BaselineId:    run.BaselineId,
		BatchIds:      fingerprintStoredJSON(string(run.BatchIds)),
		CreatedAt:     run.CreatedAt,
		StartedAt:     run.StartedAt,
		FinishedAt:    run.FinishedAt,
		Status:        run.Status,
		Result:        run.Result,
		PAudit:        run.PAudit,
		PurityFlags:   fingerprintStoredJSON(run.PurityFlags),
		Attribution:   fingerprintStoredJSON(run.Attribution),
		MixEstimate:   fingerprintStoredJSON(run.MixEstimate),
		TokensUsed:    run.TokensUsed,
		CostEstimate:  run.CostEstimate,
		Progress:      fingerprintStoredJSON(run.Progress),
		Error:         run.Error,
		LogIndex:      run.LogIndex,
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
