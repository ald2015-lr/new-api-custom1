package controller

import (
	"errors"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
)

func GetModelPricingConfig(c *gin.Context) {
	snapshot, err := model.GetModelPricingSnapshot(c.QueryArray("model"))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, snapshot)
}

func GetModelPricingIssues(c *gin.Context) {
	issues, err := model.GetModelPricingIssues("")
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, issues)
}

func PreviewModelPricingConversion(c *gin.Context) {
	var request struct {
		ModelName string              `json:"model_name"`
		Pricing   model.PricingValues `json:"pricing"`
	}
	if err := common.DecodeJson(c.Request.Body, &request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "message": err.Error()})
		return
	}
	preview, err := model.PreviewModelPricingConversion(request.ModelName, request.Pricing)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, preview)
}

func PreviewModelPricing(c *gin.Context) {
	var request struct {
		ModelName string              `json:"model_name"`
		Pricing   model.PricingValues `json:"pricing"`
	}
	if err := common.DecodeJson(c.Request.Body, &request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "message": err.Error()})
		return
	}
	preview, err := model.PreviewModelPricing(request.ModelName, request.Pricing)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, model.ModelPricingDescription{
		Effective:      preview,
		CacheWriteMode: model.ResolveCacheWriteMode(request.ModelName, request.Pricing),
		BillingDetails: model.ResolveLegacyBillingDetails(request.ModelName, preview, request.Pricing),
	})
}

type modelPricingChangesRequest struct {
	Changes []model.ModelPricingChange `json:"changes"`
}

// UpdateModelPricingConfig saves the prices of several models, all or none, and
// answers with their saved prices. When models are refused, data.errors names
// every one of them and why.
func UpdateModelPricingConfig(c *gin.Context) {
	var request modelPricingChangesRequest
	if err := common.DecodeJson(c.Request.Body, &request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "message": err.Error()})
		return
	}
	entries, err := model.SaveModelPricing(request.Changes)
	if err != nil {
		writeModelPricingError(c, err)
		return
	}
	names := make([]string, 0, len(request.Changes))
	for _, change := range request.Changes {
		names = append(names, change.ModelName)
	}
	recordManageAudit(c, "model.pricing.update", map[string]any{"models": names})
	common.ApiSuccess(c, gin.H{"updated_models": names, "entries": entries})
}

// CheckModelPricingConfig tells for the changes of a PATCH whose answer did not
// arrive which of them are stored. It changes nothing.
func CheckModelPricingConfig(c *gin.Context) {
	var request modelPricingChangesRequest
	if err := common.DecodeJson(c.Request.Body, &request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "message": err.Error()})
		return
	}
	check, err := model.CheckModelPricing(request.Changes)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, check)
}

// writeModelPricingError answers a save that stored nothing: 409 when somebody
// else saved one of the models meanwhile, else 400, or 500 when the database is
// the reason.
func writeModelPricingError(c *gin.Context, err error) {
	var refused *model.ModelPricingRefusedError
	if !errors.As(err, &refused) {
		var message *common.Message
		status := http.StatusBadRequest
		if errors.As(err, &message) {
			status = http.StatusInternalServerError
		}
		common.ApiErrorStatus(c, status, err)
		return
	}
	status := http.StatusBadRequest
	var conflicts []string
	for _, item := range refused.Models {
		if item.Code == model.ModelPricingRefusedConflict {
			status = http.StatusConflict
			conflicts = append(conflicts, item.ModelName)
		}
	}
	// A single model's reason is the message; it names the model.
	message := error(refused)
	const named = 5
	switch {
	case len(conflicts) == len(refused.Models) && len(conflicts) <= named:
		message = common.NewMessage("The prices of {{models}} were changed in the meantime. Nothing was saved: reload the prices and make your change again.", map[string]any{"models": strings.Join(conflicts, ", ")})
	case len(conflicts) == len(refused.Models):
		message = common.NewMessage("The prices of {{models}} and {{count}} more models were changed in the meantime. Nothing was saved: reload the prices and make your change again.", map[string]any{"models": strings.Join(conflicts[:named], ", "), "count": len(conflicts) - named})
	case len(refused.Models) > 1:
		first := refused.Models[0]
		reason := any(first.Message)
		if first.MessageKey != "" {
			// A message of its own, which the console translates too.
			reason = common.NewMessage(first.MessageKey, first.MessageParams)
		}
		message = common.NewMessage("Nothing was saved: {{count}} models were refused. The first is {{model}}: {{reason}}", map[string]any{"count": len(refused.Models), "model": first.ModelName, "reason": reason})
	}
	common.ApiErrorStatus(c, status, message, gin.H{"data": gin.H{"errors": refused.Models}})
}

// ConvertAllModelPricing previews (dry_run=true) or saves the conversion of
// every stored legacy price to a billing expression. With expected_versions, the
// versions of the preview by model, it refuses prices changed since the preview.
func ConvertAllModelPricing(c *gin.Context) {
	var request struct {
		DryRun           *bool             `json:"dry_run"`
		ExpectedVersions map[string]string `json:"expected_versions"`
	}
	if err := common.DecodeJson(c.Request.Body, &request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "message": err.Error()})
		return
	}
	if request.DryRun == nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "message": "dry_run is required"})
		return
	}
	result, err := model.ConvertAllModelPricing(*request.DryRun, request.ExpectedVersions)
	if err != nil {
		writeModelPricingError(c, err)
		return
	}
	if !*request.DryRun {
		converted := make([]string, 0, len(result.Converted))
		for _, item := range result.Converted {
			converted = append(converted, item.Model)
		}
		reconverted := make([]string, 0, len(result.Suspicious))
		for _, item := range result.Suspicious {
			if item.Reconverted {
				reconverted = append(reconverted, item.Model)
			}
		}
		if len(converted) > 0 || len(reconverted) > 0 {
			recordManageAudit(c, "model.pricing.convert_all", map[string]any{"models": converted, "reconverted_models": reconverted})
		}
	}
	common.ApiSuccess(c, result)
}
