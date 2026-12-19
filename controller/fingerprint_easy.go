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
	"context"
	"errors"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/fingerprint"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// Admin endpoints of the simpler model audit setup (model_audit permission,
// under /api/fingerprints/admin): vendor keys, the site's model names, bulk add
// and enable-ready, the OpenRouter catalog and one-click setup with its
// registration queue, the setup status, and the key-less quick checks.

const (
	// fingerprintBulkMaxBodyBytes bounds the body of POST /audit-targets/bulk.
	fingerprintBulkMaxBodyBytes = 256 << 10
	// fingerprintMaxProviders bounds a proposal's provider pin.
	fingerprintMaxProviders = 4
	// fingerprintRegisterMaxItems bounds POST /quick-setup/register.
	fingerprintRegisterMaxItems = 20
	// fingerprintQueueDroppedDays is how long a dropped queue item is listed.
	fingerprintQueueDroppedDays = 7
)

var fingerprintProviderSlug = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// fingerprintReadOnlyPosts are the admin POST routes that only read (an
// estimate, a proposal): the console calls them while the owner types or
// picks names, and dropping the caches on each would rebuild the heavy
// views (the site's model names, the overview) for nothing.
var fingerprintReadOnlyPosts = []string{
	"/api/fingerprints/admin/quick-checks/estimate",
	"/api/fingerprints/admin/quick-setup/propose",
}

// FingerprintConsoleWrites drops this node's console caches after every
// write of the admin API, so the next read of this node is current.
func FingerprintConsoleWrites(c *gin.Context) {
	c.Next()
	if c.Request.Method != http.MethodGet && !slices.Contains(fingerprintReadOnlyPosts, c.FullPath()) {
		fingerprint.InvalidateConsoleCaches()
	}
}

// fingerprintFresh reports ?fresh=1 (bypass the console caches).
func fingerprintFresh(c *gin.Context) bool { return c.Query("fresh") == "1" }

// ---------------------------------------------------------------------------
// Vendor keys
// ---------------------------------------------------------------------------

// fingerprintVendorSource reads :source, answering the refusal itself.
func fingerprintVendorSource(c *gin.Context) (string, bool) {
	source := c.Param("source")
	if !fingerprint.VendorKeySourceValid(source) {
		common.ApiErrorT(c, "Unknown key source {{source}}", map[string]any{"source": source})
		return "", false
	}
	return source, true
}

// ListFingerprintVendorKeys answers the four vendor keys (never the key),
// whether this node's data key is usable, and which node answered.
func ListFingerprintVendorKeys(c *gin.Context) {
	views, err := fingerprint.ListVendorKeyViews()
	if err != nil {
		common.ApiError(c, err)
		return
	}
	_, keyErr := fingerprint.DataKey()
	c.JSON(http.StatusOK, gin.H{"success": true, "message": "", "data": views, "data_key_ok": keyErr == nil, "node": common.NodeName})
}

// fingerprintVendorKeyRequest is the body of PUT /vendor-keys/:source.
type fingerprintVendorKeyRequest struct {
	APIKey string `json:"api_key"`
}

// SetFingerprintVendorKey stores the key of :source sealed with the data
// key; the operation audit names the source only.
func SetFingerprintVendorKey(c *gin.Context) {
	source, ok := fingerprintVendorSource(c)
	if !ok {
		return
	}
	var req fingerprintVendorKeyRequest
	if _, err := decodeFingerprintRequest(c, &req); err != nil {
		common.ApiErrorT(c, "Invalid request parameters: {{error}}", map[string]any{"error": err.Error()})
		return
	}
	if _, err := fingerprint.SetVendorKey(source, req.APIKey, c.GetInt("id")); err != nil {
		common.ApiError(c, err)
		return
	}
	recordManageAudit(c, "fingerprint.vendor_key.set", map[string]any{"source": source})
	views, err := fingerprint.ListVendorKeyViews()
	if err != nil {
		common.ApiError(c, err)
		return
	}
	i := slices.IndexFunc(views, func(v fingerprint.VendorKeyView) bool { return v.Source == source })
	common.ApiSuccessT(c, "Vendor key saved", views[i])
}

// DeleteFingerprintVendorKey deletes the key of :source and answers how
// many references used it.
func DeleteFingerprintVendorKey(c *gin.Context) {
	source, ok := fingerprintVendorSource(c)
	if !ok {
		return
	}
	if err := model.DeleteFpVendorKey(source); err != nil {
		common.ApiError(c, err)
		return
	}
	recordManageAudit(c, "fingerprint.vendor_key.delete", map[string]any{"source": source})
	views, err := fingerprint.ListVendorKeyViews()
	if err != nil {
		common.ApiError(c, err)
		return
	}
	i := slices.IndexFunc(views, func(v fingerprint.VendorKeyView) bool { return v.Source == source })
	common.ApiSuccessT(c, "Vendor key deleted", gin.H{"source": source, "references_using": views[i].ReferencesUsing})
}

// CheckFingerprintVendorKey calls the source's free metadata endpoint with
// the stored key and answers the outcome (only the status code is read).
func CheckFingerprintVendorKey(c *gin.Context) {
	source, ok := fingerprintVendorSource(c)
	if !ok {
		return
	}
	result, err := fingerprint.CheckVendorKey(c.Request.Context(), source)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	data := gin.H{"source": source, "status": result.Status, "http_status": result.HTTPStatus}
	switch result.Status {
	case fingerprint.VendorKeyCheckOK:
		common.ApiSuccessT(c, "The key works", data)
	case fingerprint.VendorKeyCheckUnauthorized:
		common.ApiErrorStatus(c, http.StatusOK, common.NewMessage("The key was refused ({{status}})", map[string]any{"status": result.HTTPStatus}), gin.H{"data": data})
	case fingerprint.VendorKeyCheckUnreachable:
		common.ApiErrorStatus(c, http.StatusOK, common.NewMessage("{{source}} could not be reached", map[string]any{"source": source}), gin.H{"data": data})
	default:
		common.ApiErrorStatus(c, http.StatusOK, common.NewMessage("The check failed ({{status}})", map[string]any{"status": result.HTTPStatus}), gin.H{"data": data})
	}
}

// ---------------------------------------------------------------------------
// Site model names, bulk add, enable-ready
// ---------------------------------------------------------------------------

// fingerprintGroupParam reads a group (at most 64 bytes, no control
// characters), answering the refusal itself.
func fingerprintGroupParam(c *gin.Context, group string) (string, bool) {
	group = strings.TrimSpace(group)
	if len(group) > 64 || strings.ContainsFunc(group, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		common.ApiErrorT(c, "Invalid parameters")
		return "", false
	}
	return group, true
}

// ListFingerprintSiteModels answers the site's model names of ?audit_group
// grouped by real model (?q= filters).
func ListFingerprintSiteModels(c *gin.Context) {
	group, ok := fingerprintGroupParam(c, c.Query("audit_group"))
	if !ok {
		return
	}
	q := c.Query("q")
	if len(q) > 128 {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	list, err := fingerprint.SiteModels(group, q, fingerprintNow(), fingerprintFresh(c))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, list)
}

// BulkAddFingerprintAuditTargets adds site names as audit targets: enabled
// when ready, else disabled until their baseline is ready.
func BulkAddFingerprintAuditTargets(c *gin.Context) {
	var req fingerprint.BulkAddRequest
	present, err := decodeFingerprintRequestLimit(c, &req, fingerprintBulkMaxBodyBytes)
	if err != nil {
		common.ApiErrorT(c, "Invalid request parameters: {{error}}", map[string]any{"error": err.Error()})
		return
	}
	// Quick check is the default audit: an absent member means on.
	if !present["quick_check"] {
		req.QuickCheck = true
	}
	group, ok := fingerprintGroupParam(c, req.AuditGroup)
	if !ok {
		return
	}
	req.AuditGroup = group
	result, err := fingerprint.BulkAddTargets(req, fingerprintNow())
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if result.PendingCount == 0 {
		common.ApiSuccessT(c, "Added {{created}} site names", result, map[string]any{"created": len(result.Created)})
		return
	}
	common.ApiSuccessT(c, "Added {{created}} site names, {{pending}} wait for their baseline", result,
		map[string]any{"created": len(result.Created), "pending": result.PendingCount})
}

// BulkUpdateFingerprintAuditTargets answers POST
// /audit-targets/bulk-update: the regular quick checks and deep comparison
// of up to 1000 targets (200 when deep comparison changes) at once.
func BulkUpdateFingerprintAuditTargets(c *gin.Context) {
	var req fingerprint.BulkUpdateRequest
	if _, err := decodeFingerprintRequestLimit(c, &req, fingerprintBulkMaxBodyBytes); err != nil {
		common.ApiErrorT(c, "Invalid request parameters: {{error}}", map[string]any{"error": err.Error()})
		return
	}
	result, err := fingerprint.BulkUpdateTargets(c.Request.Context(), req, fingerprintNow())
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccessT(c, "Updated {{n}} site names", result, map[string]any{"n": result.Updated})
}

// fingerprintEnableReadyRequest is the body of POST /audit-targets/enable-ready.
type fingerprintEnableReadyRequest struct {
	IDs []int64 `json:"ids"`
}

// EnableReadyFingerprintAuditTargets enables the pending targets whose
// checks pass now.
func EnableReadyFingerprintAuditTargets(c *gin.Context) {
	var req fingerprintEnableReadyRequest
	if _, err := decodeFingerprintRequest(c, &req); err != nil {
		common.ApiErrorT(c, "Invalid request parameters: {{error}}", map[string]any{"error": err.Error()})
		return
	}
	result, err := fingerprint.EnableReadyTargets(req.IDs, fingerprintNow())
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccessT(c, "Enabled {{count}} site names", result, map[string]any{"count": len(result.Enabled)})
}

// ---------------------------------------------------------------------------
// Catalog and one-click setup
// ---------------------------------------------------------------------------

// SearchFingerprintCatalog searches the cached OpenRouter catalog
// (?q=&vendor=&limit=); when it could not be loaded the answer says so
// (available false) and the console falls back to manual fields.
func SearchFingerprintCatalog(c *gin.Context) {
	vendor := c.Query("vendor")
	limit := 20
	if text := c.Query("limit"); text != "" {
		n, err := strconv.Atoi(text)
		if err != nil || n < 1 || n > 50 {
			common.ApiErrorT(c, "Invalid parameters")
			return
		}
		limit = n
	}
	if vendor != "" && fingerprint.DefaultProviderOnly(vendor) == nil || len(c.Query("q")) > 128 {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	models, fetchedAt, ok := fingerprint.Catalog(c.Request.Context())
	data := gin.H{"available": ok, "fetched_at": fetchedAt, "error": nil, "items": []fingerprint.CatalogModel{}}
	if !ok {
		data["error"] = fingerprint.ErrCatalogUnavailable
	} else {
		data["items"] = fingerprint.SearchCatalog(models, c.Query("q"), vendor, limit)
	}
	common.ApiSuccess(c, data)
}

// fingerprintProposeRequest is the body of POST /quick-setup/propose.
type fingerprintProposeRequest struct {
	Names      []string `json:"names"`
	AuditGroup string   `json:"audit_group"`
}

// ProposeFingerprintQuickSetup proposes how to register the real models of
// site names; it writes nothing.
func ProposeFingerprintQuickSetup(c *gin.Context) {
	var req fingerprintProposeRequest
	if _, err := decodeFingerprintRequest(c, &req); err != nil {
		common.ApiErrorT(c, "Invalid request parameters: {{error}}", map[string]any{"error": err.Error()})
		return
	}
	group, ok := fingerprintGroupParam(c, req.AuditGroup)
	if !ok {
		return
	}
	proposals, err := fingerprint.ProposeSetup(c.Request.Context(), req.Names, group)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, proposals)
}

// fingerprintApplyDiscriminator is the discriminator of an apply request.
type fingerprintApplyDiscriminator struct {
	ReferenceId     int64   `json:"reference_id"`
	ModelKey        string  `json:"model_key"`
	UpstreamModel   string  `json:"upstream_model"`
	PriceInputPerM  float64 `json:"price_input_per_m"`
	PriceOutputPerM float64 `json:"price_output_per_m"`
}

// fingerprintApplyRequest is the body of POST /quick-setup/apply.
type fingerprintApplyRequest struct {
	ModelKey        string                        `json:"model_key"`
	Vendor          string                        `json:"vendor"`
	SourceType      string                        `json:"source_type"`
	UpstreamModel   string                        `json:"upstream_model"`
	ProviderOnly    []string                      `json:"provider_only"`
	PriceInputPerM  float64                       `json:"price_input_per_m"`
	PriceOutputPerM float64                       `json:"price_output_per_m"`
	Reasoning       *bool                         `json:"reasoning"`
	ReferenceId     int64                         `json:"reference_id"`
	Discriminator   fingerprintApplyDiscriminator `json:"discriminator"`
	Names           []string                      `json:"names"`
	AuditGroup      string                        `json:"audit_group"`
	Relay           bool                          `json:"relay"`
	// QuickCheck is accepted for older consoles; the names always get the
	// regular quick checks (the default audit).
	QuickCheck bool                            `json:"quick_check"`
	Options    fingerprint.RegistrationOptions `json:"options"`
}

// errFingerprintUnpricedReference refuses a reference without list prices
// while the daily caps are in USD: every audit of it would book 0 USD.
var errFingerprintUnpricedReference = common.NewMessage("Reference prices must be above 0 while the daily caps are in USD")

// checkFingerprintUpstream checks a manual upstream model id.
func checkFingerprintUpstream(id string) error {
	if len(id) > fingerprintMaxModelKeyBytes || strings.ContainsFunc(id, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return common.NewMessage("Model name {{model}} is invalid", map[string]any{"model": id})
	}
	return nil
}

// fingerprintSetupReference finds the reference (modelKey, sourceType) or
// creates it with role, no key of its own (the vendor key of its source),
// the default profile of its source with upstream, prices and discriminator
// ids, validated as saveFingerprintReference validates. It reports whether
// it was created.
func fingerprintSetupReference(modelKey, sourceType, vendor, role, upstream string, providers []string, reasoning bool,
	priceIn, priceOut float64, discriminators []int64) (*model.FpReference, bool, error) {
	existing, err := model.GetFpReferenceByModelSource(modelKey, sourceType)
	if err != nil || existing != nil {
		return existing, false, err
	}
	ref := &model.FpReference{ModelKey: modelKey, SourceType: sourceType, Vendor: vendor, Role: role, Enabled: true,
		PriceInputPerM: priceIn, PriceOutputPerM: priceOut}
	if !fingerprintModelKeyValid(ref.ModelKey) {
		return nil, false, common.NewMessage("Model name {{model}} is invalid", map[string]any{"model": ref.ModelKey})
	}
	if err := checkFingerprintUpstream(upstream); err != nil {
		return nil, false, err
	}
	if err := checkFingerprintReferencePrices(ref); err != nil {
		return nil, false, err
	}
	if operation_setting.GetFingerprintSetting().BudgetUnit != operation_setting.FingerprintBudgetUnitTokens &&
		(ref.PriceInputPerM <= 0 || ref.PriceOutputPerM <= 0) {
		return nil, false, errFingerprintUnpricedReference
	}
	protocol, err := fingerprint.ReferenceProtocol(ref)
	if err != nil {
		return nil, false, err
	}
	ref.Protocol = string(protocol)
	profile := fingerprint.DefaultReferenceProfile(vendor, sourceType, reasoning)
	profile.UpstreamModel = strings.TrimSpace(upstream)
	if err := profile.Validate(); err != nil {
		return nil, false, err
	}
	text, err := common.Marshal(profile)
	if err != nil {
		return nil, false, err
	}
	ref.ParamsProfile = string(text)
	if len(providers) == 0 && sourceType == fingerprint.SourceTypeOpenRouter {
		providers = fingerprint.DefaultProviderOnly(vendor)
	}
	if sourceType != fingerprint.SourceTypeOpenRouter {
		providers = nil
	}
	if err := ref.SetProviderOnly(providers); err != nil {
		return nil, false, err
	}
	if err := ref.SetDiscriminatorIDs(discriminators); err != nil {
		return nil, false, err
	}
	if err := checkFingerprintReferenceSource(ref, "", providers); err != nil {
		return nil, false, err
	}
	if err := model.SaveFpReference(ref); err != nil {
		return nil, false, err
	}
	return ref, true, nil
}

// fingerprintSetupReferenceView is a reference of an apply answer: the
// reference view and whether this call created it (and, for the target
// reference, whether it added the discriminator to its list).
type fingerprintSetupReferenceView struct {
	fingerprintReferenceResponse
	Created bool  `json:"created"`
	Changed *bool `json:"changed,omitempty"`
}

// ApplyFingerprintQuickSetup creates (or reuses) the discriminator and the
// reference of a proposal, adds the names pointed at the model key, and
// plans the registration unless a fresh baseline exists. Each step is
// idempotent: a repeat reuses what an earlier call created.
func ApplyFingerprintQuickSetup(c *gin.Context) {
	var req fingerprintApplyRequest
	if _, err := decodeFingerprintRequest(c, &req); err != nil {
		common.ApiErrorT(c, "Invalid request parameters: {{error}}", map[string]any{"error": err.Error()})
		return
	}
	req.ModelKey, req.Vendor, req.SourceType = strings.TrimSpace(req.ModelKey), strings.TrimSpace(req.Vendor), strings.TrimSpace(req.SourceType)
	if req.SourceType != fingerprint.SourceTypeOfficial && req.SourceType != fingerprint.SourceTypeOpenRouter {
		common.ApiErrorT(c, "Source type must be official or openrouter")
		return
	}
	if fingerprint.DefaultProviderOnly(req.Vendor) == nil {
		common.ApiErrorT(c, "Vendor must be openai, anthropic or google")
		return
	}
	if len(req.ProviderOnly) > fingerprintMaxProviders {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	for _, slug := range req.ProviderOnly {
		if !fingerprintProviderSlug.MatchString(slug) {
			common.ApiErrorT(c, "Invalid parameters")
			return
		}
	}
	for _, price := range []float64{req.PriceInputPerM, req.PriceOutputPerM, req.Discriminator.PriceInputPerM, req.Discriminator.PriceOutputPerM} {
		if math.IsNaN(price) || math.IsInf(price, 0) || price < 0 {
			common.ApiErrorT(c, "Token prices must be between {{min}} and {{max}} USD per million tokens",
				map[string]any{"min": 0, "max": fingerprintMaxTokenPriceUSD})
			return
		}
	}
	group, ok := fingerprintGroupParam(c, req.AuditGroup)
	if !ok {
		return
	}
	reasoning := req.Reasoning == nil || *req.Reasoning
	if req.ReferenceId > 0 && req.ReferenceId == req.Discriminator.ReferenceId ||
		req.ReferenceId == 0 && req.Discriminator.ReferenceId == 0 && strings.TrimSpace(req.Discriminator.ModelKey) == req.ModelKey {
		common.ApiErrorT(c, "A reference cannot be its own discriminator")
		return
	}

	// 1. The discriminator.
	var disc *model.FpReference
	discCreated := false
	var err error
	if req.Discriminator.ReferenceId > 0 {
		if disc, ok = loadFingerprintReference(c, req.Discriminator.ReferenceId); !ok {
			return
		}
	} else {
		if disc, discCreated, err = fingerprintSetupReference(strings.TrimSpace(req.Discriminator.ModelKey), req.SourceType, req.Vendor,
			model.FpReferenceRoleDiscriminator, req.Discriminator.UpstreamModel, req.ProviderOnly, reasoning,
			req.Discriminator.PriceInputPerM, req.Discriminator.PriceOutputPerM, nil); err != nil {
			common.ApiError(c, err)
			return
		}
	}

	// 2. The reference.
	var ref *model.FpReference
	created, changed := false, false
	if req.ReferenceId > 0 {
		if ref, ok = loadFingerprintReference(c, req.ReferenceId); !ok {
			return
		}
	} else if ref, created, err = fingerprintSetupReference(req.ModelKey, req.SourceType, req.Vendor, model.FpReferenceRoleReference,
		req.UpstreamModel, req.ProviderOnly, reasoning, req.PriceInputPerM, req.PriceOutputPerM, []int64{disc.Id}); err != nil {
		common.ApiError(c, err)
		return
	}
	if ref.Id == disc.Id {
		common.ApiErrorT(c, "A reference cannot be its own discriminator")
		return
	}
	if !created {
		ids, err := ref.GetDiscriminatorIDs()
		if err != nil {
			common.ApiError(c, err)
			return
		}
		if !slices.Contains(ids, disc.Id) {
			// The bound a reference edit enforces.
			if len(ids) >= fingerprintMaxDiscriminators {
				common.ApiErrorT(c, "A reference can have at most {{max}} discriminators", map[string]any{"max": fingerprintMaxDiscriminators})
				return
			}
			if err := ref.SetDiscriminatorIDs(append(ids, disc.Id)); err != nil {
				common.ApiError(c, err)
				return
			}
			if err := model.SaveFpReference(ref); err != nil {
				common.ApiError(c, err)
				return
			}
			changed = true
		}
	}

	// 3. The names.
	data := gin.H{"targets": []fingerprint.BulkCreated{}, "skipped_names": []fingerprint.BulkSkipped{}, "baseline": nil, "plan": nil, "plan_error": nil}
	if len(req.Names) > 0 {
		// One-click setup prepares deep comparison; the names also get the
		// regular quick checks (the default audit).
		bulk, err := fingerprint.BulkAddTargets(fingerprint.BulkAddRequest{Names: req.Names, AuditGroup: group, Relay: req.Relay,
			QuickCheck: true, Deep: true, BaselineModelKey: ref.ModelKey}, fingerprintNow())
		if err != nil {
			common.ApiError(c, err)
			return
		}
		data["targets"], data["skipped_names"] = bulk.Created, bulk.Skipped
	}

	// 4. The plan, unless a fresh baseline serves the key.
	stored, err := fingerprint.StoredVendorKeySources()
	if err != nil {
		common.ApiError(c, err)
		return
	}
	data["reference"] = fingerprintSetupReferenceView{fingerprintReferenceView(ref, stored), created, &changed}
	data["discriminator"] = fingerprintSetupReferenceView{fingerprintReferenceView(disc, stored), discCreated, nil}
	baseline, _, err := fingerprint.SelectAuditBaseline(ref.ModelKey)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if baseline != nil {
		data["baseline"] = gin.H{"id": baseline.Id, "status": baseline.Status, "fresh": fingerprint.BaselineFreshNow(baseline)}
	}
	if baseline == nil || !fingerprint.BaselineFreshNow(baseline) {
		opts := req.Options
		if opts.FCQuestions == 0 {
			opts.FCQuestions = fingerprintDefaultFCQuestions(len(req.Names))
		}
		plan, err := planFingerprintRegistration(ref, opts)
		if err != nil {
			data["plan_error"] = fingerprintMessage(err)
		} else {
			data["plan"] = plan
		}
	}
	common.ApiSuccessT(c, "Saved successfully", data)
}

// fingerprintDefaultFCQuestions is the console's FC question count of a
// registration serving names site names: three batches for several names,
// two for one, of the active method's batch size (the settings' without
// an active method).
func fingerprintDefaultFCQuestions(names int) int {
	perBatch := operation_setting.GetFingerprintSetting().FCQuestionsPerBatch
	if version, err := model.GetActiveFpMethodVersion(); err == nil && version != nil {
		if def, err := fingerprint.LoadMethodDefinition(version); err == nil && def.Suite.FC.QuestionsPerBatch > 0 {
			perBatch = def.Suite.FC.QuestionsPerBatch
		}
	}
	if names >= 2 {
		return 3 * perBatch
	}
	return 2 * perBatch
}

// fingerprintMessage is err as a console message (internal errors logged).
func fingerprintMessage(err error) *common.Message {
	var message *common.Message
	if errors.As(err, &message) {
		return message
	}
	common.SysError(common.LogText("fingerprint console: %v", err))
	return common.NewMessage("Internal Server Error!")
}

// fingerprintRegisterItem is one confirmed plan of POST /quick-setup/register.
type fingerprintRegisterItem struct {
	ReferenceId int64                           `json:"reference_id"`
	PlanHash    string                          `json:"plan_hash"`
	Options     fingerprint.RegistrationOptions `json:"options"`
}

// fingerprintRegisterManyRequest is the body of POST /quick-setup/register.
type fingerprintRegisterManyRequest struct {
	Items           []fingerprintRegisterItem `json:"items"`
	ConfirmTotalUSD float64                   `json:"confirm_total_usd"`
}

// RegisterFingerprintQuickSetup confirms several plans at once with their
// total: it re-plans each (any changed hash refuses everything with the new
// plans), checks the total, starts the first registration when none runs
// and queues the rest, which the quick-check task starts one after another.
func RegisterFingerprintQuickSetup(c *gin.Context) {
	var req fingerprintRegisterManyRequest
	if _, err := decodeFingerprintRequest(c, &req); err != nil {
		common.ApiErrorT(c, "Invalid request parameters: {{error}}", map[string]any{"error": err.Error()})
		return
	}
	if len(req.Items) == 0 || len(req.Items) > fingerprintRegisterMaxItems || math.IsNaN(req.ConfirmTotalUSD) || req.ConfirmTotalUSD < 0 {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	type planned struct {
		ref  *model.FpReference
		plan fingerprint.RegistrationPlan
	}
	var items []planned
	var plans []fingerprint.RegistrationPlan
	changed, total := false, 0.0
	for _, item := range req.Items {
		if !fingerprintPlanHashValid(item.PlanHash) || slices.ContainsFunc(items, func(p planned) bool { return p.ref.Id == item.ReferenceId }) {
			common.ApiErrorT(c, "Invalid parameters")
			return
		}
		ref, ok := loadFingerprintReference(c, item.ReferenceId)
		if !ok {
			return
		}
		plan, err := planFingerprintRegistration(ref, item.Options)
		if err != nil {
			common.ApiError(c, err)
			return
		}
		changed = changed || plan.Hash != item.PlanHash
		total += plan.CostUSD
		items = append(items, planned{ref, plan})
		plans = append(plans, plan)
	}
	if changed {
		common.ApiErrorStatus(c, http.StatusOK, errFingerprintEstimateChanged, gin.H{"data": gin.H{"plans": plans}})
		return
	}
	if total > req.ConfirmTotalUSD+0.005 {
		common.ApiErrorStatus(c, http.StatusOK, common.NewMessage("The estimate changed to {{amount}} USD; confirm again",
			map[string]any{"amount": strconv.FormatFloat(total, 'f', 2, 64)}), gin.H{"data": gin.H{"plans": plans}})
		return
	}
	active, err := model.GetActiveSystemTask(model.SystemTaskTypeFingerprintRegister)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	var started gin.H
	rest := items
	if active == nil {
		// Another start between the check and here makes this one wait in
		// the queue with the rest, as confirmed, instead of failing.
		run, _, err := startFingerprintRegistration(items[0].ref, items[0].plan)
		switch {
		case err == nil:
			started, rest = gin.H{"reference_id": items[0].ref.Id, "run_id": run.Id}, items[1:]
		case !errors.Is(err, errFingerprintRegistrationRunning):
			common.ApiError(c, err)
			return
		}
	}
	rows := make([]model.FpRegistrationQueue, 0, len(rest))
	for _, item := range rest {
		options, err := common.Marshal(item.plan.Options)
		if err != nil {
			common.ApiError(c, err)
			return
		}
		rows = append(rows, model.FpRegistrationQueue{ReferenceId: item.ref.Id, PlanHash: item.plan.Hash, Options: string(options),
			ConfirmedUsd: item.plan.CostUSD, QueuedBy: c.GetInt("id")})
	}
	if err := model.QueueFpRegistrations(rows, fingerprintNow()); err != nil {
		common.ApiError(c, err)
		return
	}
	queued := make([]int64, len(rows))
	for i := range rows {
		queued[i] = rows[i].Id
	}
	if len(rows) > 0 {
		if _, _, err := service.EnqueueSystemTask(model.SystemTaskTypeFingerprintQuickCheck, nil); err != nil {
			common.SysError(common.LogText("fingerprint registration queue: the quick-check task could not be queued: %v", err))
		}
	}
	var startedData any
	if started != nil {
		startedData = started
	}
	common.ApiSuccessT(c, "Registration started; {{count}} more queued", gin.H{"started": startedData, "queued": queued},
		map[string]any{"count": len(rows)})
}

// fingerprintQueueView is a registration queue row for the console.
type fingerprintQueueView struct {
	model.FpRegistrationQueue
	ModelKey   string          `json:"model_key"`
	SourceType string          `json:"source_type"`
	ErrorMsg   *common.Message `json:"error"`
}

// ListFingerprintRegistrationQueue lists the queued and starting
// registrations and those dropped in the last 7 days, with the reason.
func ListFingerprintRegistrationQueue(c *gin.Context) {
	rows, err := model.ListFpRegistrationQueue(fingerprintNow() - fingerprintQueueDroppedDays*86400)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	ids := make([]int64, len(rows))
	for i := range rows {
		ids[i] = rows[i].ReferenceId
	}
	refs, err := model.GetFpReferencesByIDs(ids)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	views := make([]fingerprintQueueView, len(rows))
	for i, row := range rows {
		view := fingerprintQueueView{FpRegistrationQueue: row}
		if j := slices.IndexFunc(refs, func(r model.FpReference) bool { return r.Id == row.ReferenceId }); j >= 0 {
			view.ModelKey, view.SourceType = refs[j].ModelKey, refs[j].SourceType
		}
		if strings.TrimSpace(row.Error) != "" {
			var message common.Message
			if common.UnmarshalJsonStr(row.Error, &message) == nil && message.Key != "" {
				view.ErrorMsg = &message
			}
		}
		views[i] = view
	}
	common.ApiSuccess(c, views)
}

// DeleteFingerprintRegistrationQueueItem removes a queued registration, or
// dismisses a dropped one.
func DeleteFingerprintRegistrationQueueItem(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	cancelled, err := model.CancelFpRegistrationQueue(id, fingerprintNow())
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if cancelled {
		common.ApiSuccessT(c, "Removed from the queue", gin.H{"id": id})
		return
	}
	row, err := model.GetFpRegistrationQueue(id)
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		common.ApiErrorT(c, "Queue item {{id}} was not found", map[string]any{"id": id})
	case err != nil:
		common.ApiError(c, err)
	case row.Status == model.FpRegQueueCancelled:
		// Already out of the queue: a repeated remove answers as the first.
		common.ApiSuccessT(c, "Removed from the queue", gin.H{"id": id})
	default:
		common.ApiErrorT(c, "Queue item {{id}} has already started", map[string]any{"id": id})
	}
}

// startNextQueuedRegistration starts the oldest queued registration when no
// registration task is active: re-planned, it starts only on the confirmed
// hash; a changed hash or a plan error drops it with the reason. The run is
// created in the transaction that marks the row started, so a row left
// starting by a stopped node is queued again only when no run was created
// for it, and one confirmation never pays twice. At most one start per
// call.
func startNextQueuedRegistration(now int64) error {
	if _, err := model.RequeueStaleFpRegistrations(now); err != nil {
		return err
	}
	active, err := model.GetActiveSystemTask(model.SystemTaskTypeFingerprintRegister)
	if err != nil || active != nil {
		return err
	}
	row, err := model.ClaimNextFpRegistrationQueue(now)
	if err != nil || row == nil {
		return err
	}
	drop := func(reason error) error {
		text, err := common.Marshal(fingerprintMessage(reason))
		if err != nil {
			return err
		}
		return model.FinishFpRegistrationQueue(row.Id, model.FpRegQueueDropped, 0, string(text), now)
	}
	ref, err := model.GetFpReference(row.ReferenceId)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return drop(common.NewMessage("Fingerprint reference not found"))
	}
	if err != nil {
		_ = model.FinishFpRegistrationQueue(row.Id, model.FpRegQueueQueued, 0, "", now)
		return err
	}
	var opts fingerprint.RegistrationOptions
	if err := common.UnmarshalJsonStr(row.Options, &opts); err != nil {
		return drop(errFingerprintEstimateChanged)
	}
	plan, err := planFingerprintRegistration(ref, opts)
	if err != nil {
		return drop(err)
	}
	if plan.Hash != row.PlanHash {
		return drop(errFingerprintEstimateChanged)
	}
	run, err := fingerprint.NewRegistrationRun(ref, plan)
	if err != nil {
		return drop(err)
	}
	err = model.DB.Transaction(func(tx *gorm.DB) error {
		if err := model.CreateFpRunTx(tx, run); err != nil {
			return err
		}
		started, err := model.StartFpRegistrationQueueTx(tx, row.Id, run.Id, now)
		if err == nil && !started {
			// Another node took the row back: no run is created.
			return errFingerprintQueueRowMoved
		}
		return err
	})
	if errors.Is(err, errFingerprintQueueRowMoved) {
		return nil
	}
	if err != nil {
		return err
	}
	fingerprint.InvalidateConsoleCaches()
	if _, err := queueFingerprintRegistration(run, plan.Hash, plan.Options); err != nil {
		if errors.Is(err, errFingerprintRegistrationRunning) {
			// The run was closed cancelled; the row waits again.
			return model.FinishFpRegistrationQueue(row.Id, model.FpRegQueueQueued, 0, "", now)
		}
		return drop(err)
	}
	return nil
}

// errFingerprintQueueRowMoved rolls back a queued registration's start when
// its row is no longer starting.
var errFingerprintQueueRowMoved = errors.New("fingerprint registration queue: the row is no longer starting")

// runFingerprintQuickCheckTask is the fingerprint_quick_check task: it
// starts the next queued registration, then runs the quick-check work.
func runFingerprintQuickCheckTask(ctx context.Context, now int64) (any, error) {
	if err := startNextQueuedRegistration(now); err != nil {
		common.SysError(common.LogText("fingerprint registration queue: %v", err))
	}
	return fingerprint.RunQuickCheckTask(ctx, now)
}

// ---------------------------------------------------------------------------
// Setup
// ---------------------------------------------------------------------------

// GetFingerprintSetup answers the first-time setup status of this node.
func GetFingerprintSetup(c *gin.Context) {
	status, err := fingerprint.BuildSetupStatus(c.Request.Context())
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, status)
}

// ---------------------------------------------------------------------------
// Quick checks
// ---------------------------------------------------------------------------

var fingerprintQuickStatuses = []string{model.FpQuickCheckStatusPending, model.FpQuickCheckStatusRunning,
	model.FpQuickCheckStatusSucceeded, model.FpQuickCheckStatusFailed, model.FpQuickCheckStatusCancelled}

// ListFingerprintQuickChecks pages through the quick checks, newest first
// (?target_id=&status=).
func ListFingerprintQuickChecks(c *gin.Context) {
	targetID, ok := fingerprintQueryID(c, "target_id")
	status := c.Query("status")
	if !ok || status != "" && !slices.Contains(fingerprintQuickStatuses, status) {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	pageInfo := logPageQuery(c)
	views, total, err := fingerprint.ListQuickCheckViews(targetID, status, pageInfo.GetStartIdx(), pageInfo.GetPageSize())
	if err != nil {
		common.ApiError(c, err)
		return
	}
	pageInfo.SetTotal(int(total))
	pageInfo.SetItems(views)
	common.ApiSuccess(c, pageInfo)
}

// ListLatestFingerprintQuickChecks answers per target the newest finished
// check per path and channel, and the active ones.
func ListLatestFingerprintQuickChecks(c *gin.Context) {
	latest, err := fingerprint.LatestQuickChecks(fingerprintNow(), fingerprintFresh(c))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, latest)
}

// GetFingerprintQuickCheck answers one check with its signals.
func GetFingerprintQuickCheck(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	view, err := fingerprint.GetQuickCheckView(id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		common.ApiErrorT(c, "Quick check {{id}} was not found", map[string]any{"id": id})
		return
	}
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, view)
}

// EstimateFingerprintQuickChecks estimates the requests and cost of checks.
func EstimateFingerprintQuickChecks(c *gin.Context) {
	var req fingerprint.QuickCheckEstimateRequest
	if _, err := decodeFingerprintRequest(c, &req); err != nil {
		common.ApiErrorT(c, "Invalid request parameters: {{error}}", map[string]any{"error": err.Error()})
		return
	}
	estimate, err := fingerprint.EstimateQuickChecks(req, fingerprintNow())
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, estimate)
}

// StartFingerprintQuickChecks queues the confirmed checks and the task. A
// changed estimate is refused with the new estimate in data.
func StartFingerprintQuickChecks(c *gin.Context) {
	var req fingerprint.QuickCheckStartRequest
	if _, err := decodeFingerprintRequest(c, &req); err != nil {
		common.ApiErrorT(c, "Invalid request parameters: {{error}}", map[string]any{"error": err.Error()})
		return
	}
	result, err := fingerprint.StartQuickChecks(req, c.GetInt("id"), fingerprintNow())
	if err != nil {
		var message *common.Message
		if errors.As(err, &message) && result.Estimate != nil {
			common.ApiErrorStatus(c, http.StatusOK, err, gin.H{"data": result.Estimate})
			return
		}
		common.ApiError(c, err)
		return
	}
	if _, _, err := service.EnqueueSystemTask(model.SystemTaskTypeFingerprintQuickCheck, nil); err != nil {
		common.SysError(common.LogText("fingerprint quick checks: the task could not be queued: %v", err))
	}
	common.ApiSuccessT(c, "Quick checks queued: {{count}}", result, map[string]any{"count": len(result.CheckIDs)})
}

// CancelFingerprintQuickCheck cancels a pending or running check.
func CancelFingerprintQuickCheck(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	cancelled, err := fingerprint.CancelQuickCheck(id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		common.ApiErrorT(c, "Quick check {{id}} was not found", map[string]any{"id": id})
		return
	}
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if !cancelled {
		common.ApiErrorT(c, "Quick check {{id}} has already ended", map[string]any{"id": id})
		return
	}
	common.ApiSuccessT(c, "Cancelled", gin.H{"id": id})
}

// ---------------------------------------------------------------------------
// Dependencies
// ---------------------------------------------------------------------------

// fingerprintUsableGroups is Deps.UsableGroups: the groups the user group
// group can call, "auto" standing for its auto groups, the reference group
// left out (the expansion fingerprintChannelCandidates uses).
func fingerprintUsableGroups(group string) []string {
	var groups []string
	for usable := range service.GetUserUsableGroups(group) {
		if usable == "auto" {
			groups = append(groups, service.GetUserAutoGroup(group)...)
		} else {
			groups = append(groups, usable)
		}
	}
	groups = slices.DeleteFunc(groups, func(g string) bool { return g == fingerprint.ReferenceGroup })
	slices.Sort(groups)
	return slices.Compact(groups)
}

// fingerprintSitePrice is Deps.SitePrice: what the site charges for one
// request of name by a user of userGroup through a token of tokenGroup,
// from the public price list (model.GetPricing, the data of GET
// /api/pricing) and the ratio of that user group using that token group
// (service.GetUserGroupRatio: a special user-group ratio first, else the
// group's ratio; with "auto", the highest ratio the token may be routed
// to, so the estimate is an upper bound). Memory only. An estimate for
// quick checks: it books nothing. A billing expression is read, never
// changed (pkg/billingexpr): a single fixed request price is a per-call
// price; otherwise its token prices are its cost at 1M prompt and at 1M
// completion tokens of a 4000-token context, less its cost at none (a fixed
// surcharge inside a token expression and request rules are left out).
func fingerprintSitePrice(name, userGroup, tokenGroup string) (fingerprint.SitePrice, error) {
	unknown := fingerprint.SitePrice{Basis: fingerprint.SitePriceUnknown}
	var price *model.Pricing
	for _, p := range model.GetPricing() {
		if p.ModelName == name {
			copied := p
			price = &copied
			break
		}
	}
	if price == nil || len(price.BillingPluginVariants) > 0 {
		return unknown, nil
	}
	ratio := 0.0
	switch tokenGroup {
	case "auto":
		for _, g := range service.GetUserAutoGroup(userGroup) {
			ratio = max(ratio, service.GetUserGroupRatio(userGroup, g))
		}
	case "":
		ratio = service.GetUserGroupRatio(userGroup, userGroup)
	default:
		ratio = service.GetUserGroupRatio(userGroup, tokenGroup)
	}
	if expr := price.BillingExpr; expr != "" {
		if fixed, single, perRequest := billingexpr.FixedRequestPricing(expr); perRequest {
			if !single {
				return unknown, nil
			}
			return fingerprint.SitePrice{Basis: fingerprint.SitePricePerCall, PerCallUSD: fixed * ratio}, nil
		}
		const contextLen = 4000
		base, _, baseErr := billingexpr.RunExpr(expr, billingexpr.TokenParams{Len: contextLen})
		prompt, _, promptErr := billingexpr.RunExpr(expr, billingexpr.TokenParams{P: 1e6, Len: contextLen})
		completion, _, completionErr := billingexpr.RunExpr(expr, billingexpr.TokenParams{C: 1e6, Len: contextLen})
		in, out := (prompt-base)/1e6, (completion-base)/1e6
		if baseErr != nil || promptErr != nil || completionErr != nil || !(in >= 0) || !(out >= 0) || math.IsInf(in, 0) || math.IsInf(out, 0) {
			return unknown, nil
		}
		return fingerprint.SitePrice{Basis: fingerprint.SitePriceTokens, InputPerM: in * ratio, OutputPerM: out * ratio}, nil
	}
	switch price.QuotaType {
	case 1:
		return fingerprint.SitePrice{Basis: fingerprint.SitePricePerCall, PerCallUSD: price.ModelPrice * ratio}, nil
	case 0:
		in := price.ModelRatio * 2 * ratio
		return fingerprint.SitePrice{Basis: fingerprint.SitePriceTokens, InputPerM: in, OutputPerM: in * price.CompletionRatio}, nil
	}
	return unknown, nil
}
