package controller

import (
	"maps"
	"net/http"
	"slices"
	"strconv"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"

	"github.com/gin-gonic/gin"
)

func filterPricingByUsableGroups(pricing []model.Pricing, usableGroup map[string]string) []model.Pricing {
	if len(pricing) == 0 {
		return pricing
	}
	if len(usableGroup) == 0 {
		return []model.Pricing{}
	}

	filtered := make([]model.Pricing, 0, len(pricing))
	for _, item := range pricing {
		// The pricing cache is shared by all viewers. Rebuild group lists
		// without changing the cached variants or revealing other groups.
		item.EnableGroup = usablePricingGroups(item.EnableGroup, usableGroup)
		if len(item.EnableGroup) == 0 {
			continue
		}
		if !item.OrdinaryPricing {
			item.OrdinaryPricingGroups = nil
		} else if item.OrdinaryPricingGroups != nil {
			item.OrdinaryPricingGroups = usablePricingGroups(item.OrdinaryPricingGroups, usableGroup)
			item.OrdinaryPricing = len(item.OrdinaryPricingGroups) > 0
		}
		variants := item.BillingPluginVariants
		if len(variants) == 0 {
			filtered = append(filtered, item)
			continue
		}
		item.BillingPluginVariants = nil
		for _, variant := range variants {
			if variant.EnableGroups != nil {
				variant.EnableGroups = usablePricingGroups(variant.EnableGroups, usableGroup)
				if len(variant.EnableGroups) == 0 {
					// Preserve field units for historical logs without offering
					// this provider's price or disclosing its channel groups.
					if item.BillingPluginUsageSchemas == nil {
						item.BillingPluginUsageSchemas = make(map[string]map[string]jsplugin.UsageFieldSchema)
					}
					item.BillingPluginUsageSchemas[variant.PluginKey] = variant.BillingUsageSchema
					continue
				}
			}
			item.BillingPluginVariants = append(item.BillingPluginVariants, variant)
		}
		// Clearing a task expression must not expose a saved per-request
		// price when no remaining channel offers an ordinary quote.
		if len(item.BillingPluginVariants) == 0 && !item.OrdinaryPricing {
			item.BillingMode = ""
			item.BillingExpr = ""
			item.QuotaType = 0
			item.ModelPrice = 0
			item.PriceUnavailable = true
		}
		filtered = append(filtered, item)
	}
	return filtered
}

func usablePricingGroups(groups []string, usable map[string]string) []string {
	visible := make([]string, 0, len(groups))
	for _, group := range groups {
		if _, ok := usable[group]; ok || group == "all" {
			visible = append(visible, group)
		}
	}
	return visible
}

func GetPricing(c *gin.Context) {
	userGroup := common.GetContextKeyString(c, constant.ContextKeyUserGroup)
	restrictions := service.UserAccessRestrictionsFromContext(c)
	usableGroup := service.GetUserUsableGroups(userGroup)
	// Groups and models an administrator denied a signed-in caller are left
	// out everywhere below, as if they did not exist.
	for _, group := range restrictions.DeniedGroups {
		delete(usableGroup, group)
	}
	pricing := filterPricingByUsableGroups(model.GetPricing(), usableGroup)
	if len(restrictions.DeniedModels) > 0 {
		// pricing is already a copy of the shared cache here.
		pricing = slices.DeleteFunc(pricing, func(item model.Pricing) bool {
			_, denied := service.UserDeniedModelRule(restrictions, item.ModelName)
			return denied
		})
	}
	groupRatio := ratio_setting.GetGroupRatioCopy()
	for group := range groupRatio {
		if _, ok := usableGroup[group]; !ok {
			delete(groupRatio, group)
			continue
		}
		if userGroup != "" {
			if ratio, ok := ratio_setting.GetGroupGroupRatio(userGroup, group); ok {
				groupRatio[group] = ratio
			}
		}
	}

	// Only describe gates of groups the caller can see; their own group is never gated.
	groupAccess := operation_setting.GetGroupAccessRequirements()
	maps.DeleteFunc(groupAccess, func(g string, _ operation_setting.GroupAccessRequirement) bool {
		_, visible := usableGroup[g]
		return !visible || g == userGroup
	})

	// Free groups (users are not charged) among the groups the caller can see.
	freeGroups := slices.DeleteFunc(operation_setting.GetFreeGroups(), func(g string) bool {
		_, visible := usableGroup[g]
		return !visible
	})

	response := gin.H{
		"success":            true,
		"vendors":            model.GetVendors(),
		"group_ratio":        groupRatio,
		"usable_group":       usableGroup,
		"supported_endpoint": model.GetSupportedEndpointMap(),
		"auto_groups":        slices.DeleteFunc(service.GetUserAutoGroup(userGroup), restrictions.DeniesGroup),
		"group_access":       groupAccess,
		"free_groups":        freeGroups,
		"model_square":       operation_setting.GetModelSquareDisplay(),
		"model_order":        service.BuildModelSquareOrder(pricing),
		"pricing_version":    "a42d372ccf0b5dd13ecf71203521f9d2",
	}
	if novelAI := billing_setting.GetNovelAIPricing(); novelAI.Enabled {
		applyNovelAIPricing(pricing, novelAI)
		response["novelai_pricing"] = novelAI.Public()
	}
	response["data"] = pricing
	c.JSON(200, response)
}

// applyNovelAIPricing lists every nai-diffusion-* model at the per-image
// price of its normal free-size image while the NovelAI price table prices
// those models, in place of the model's own price, which does not apply.
// pricing holds copies of the shared pricing cache's entries.
func applyNovelAIPricing(pricing []model.Pricing, novelAI billing_setting.NovelAIPricing) {
	for i := range pricing {
		price, ok := novelAI.ModelImagePrice(pricing[i].ModelName)
		if !ok {
			continue
		}
		item := &pricing[i]
		item.QuotaType = 1
		item.ModelPrice = price
		item.ModelRatio = 0
		item.CompletionRatio = 0
		item.CacheRatio = nil
		item.CreateCacheRatio = nil
		item.ImageRatio = nil
		item.AudioRatio = nil
		item.AudioCompletionRatio = nil
		item.BillingMode = ""
		item.BillingExpr = ""
		item.BillingUsageSchema = nil
		item.BillingUsageExamples = nil
		item.BillingPluginVariants = nil
		item.BillingPluginUsageSchemas = nil
		item.OrdinaryPricing = false
		item.OrdinaryPricingGroups = nil
		item.PriceUnavailable = false
	}
}

type modelSquareUsage struct {
	ModelName  string `json:"model_name"`
	Icon       string `json:"icon,omitempty"`
	VendorName string `json:"vendor_name,omitempty"`
	VendorIcon string `json:"vendor_icon,omitempty"`
	// The usage is for readers who may see the totals of the site. Others get the
	// place of a model with usage, which the order of the model square tells too.
	Requests     *int64 `json:"requests,omitempty"`
	Tokens       *int64 `json:"tokens,omitempty"`
	RequestsRank int    `json:"requests_rank,omitempty"`
	TokensRank   int    `json:"tokens_rank,omitempty"`
}

// rankUsage returns the place of used among all, 1 for the most, and 0 for no
// usage.
func rankUsage(used int64, all []int64) int {
	if used <= 0 {
		return 0
	}
	rank := 1
	for _, other := range all {
		if other > used {
			rank++
		}
	}
	return rank
}

// GetModelSquareUsage lists every model of the model square, whichever group
// can see it, with its usage for the order preview.
func GetModelSquareUsage(c *gin.Context) {
	days := c.DefaultQuery("days", "7")
	if err := operation_setting.ValidateModelSquareOption("model_square_setting.sort_days", days); err != nil {
		common.ApiErrorStatus(c, http.StatusBadRequest, err)
		return
	}
	dayCount, _ := strconv.Atoi(days)
	totals, err := service.GetModelUsageTotals(dayCount)
	if err != nil {
		answerUsageError(c, err)
		return
	}
	usage := make(map[string]model.ModelUsageTotal, len(totals))
	var requests, tokens []int64
	for _, total := range totals {
		usage[total.ModelName] = total
		requests, tokens = append(requests, total.Requests), append(tokens, total.Tokens)
	}
	pricing := model.GetPricing()
	vendors := make(map[int]model.PricingVendor)
	for _, vendor := range model.GetVendors() {
		vendors[vendor.ID] = vendor
	}
	rows := make([]modelSquareUsage, 0, len(pricing))
	showTotals := canSeeSiteTotals(c)
	for _, item := range pricing {
		vendor := vendors[item.VendorID]
		row := modelSquareUsage{
			ModelName:  item.ModelName,
			Icon:       item.Icon,
			VendorName: vendor.Name,
			VendorIcon: vendor.Icon,
		}
		if total := usage[item.ModelName]; showTotals {
			row.Requests, row.Tokens = &total.Requests, &total.Tokens
		} else {
			row.RequestsRank, row.TokensRank = rankUsage(total.Requests, requests), rankUsage(total.Tokens, tokens)
		}
		rows = append(rows, row)
	}
	common.ApiSuccess(c, rows)
}

func ResetModelRatio(c *gin.Context) {
	defaultStr := ratio_setting.DefaultModelRatio2JSONString()
	if err := model.UpdateOption("ModelRatio", defaultStr); err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccessT(c, "Model ratios reset", nil)
}
