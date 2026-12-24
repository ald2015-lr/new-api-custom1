package controller

import (
	"slices"
	"strconv"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/gin-gonic/gin"
)

// UpdateInviteAbuseOptions saves the invite abuse rule's options that one
// save of the settings form changed, all of them or none
// (model.UpdateOptionsBulk). Saved one option per request, a save that
// stopped half-way (a failed request, a closed tab) left the rule with some
// new values and some old ones, and once that had settled the rule disabled
// accounts that neither the old nor the new settings call abusive. Other
// options are refused: PUT /api/option/ checks some of them before saving.
func UpdateInviteAbuseOptions(c *gin.Context) {
	values, ok := decodeOptionGroup(c, func(key string) bool {
		return slices.Contains(operation_setting.InviteAbuseBanOptionKeys, key)
	})
	if ok {
		saveOptionGroup(c, values)
	}
}

// GetInviteAbusePreview reports what the invite abuse rule would disable now,
// whether or not it is enabled. The optional threshold, min_redeem_quota and
// exempt_paid_inviter query parameters (validated like the options) replace
// the saved settings, so the settings form can preview values it has not
// saved yet.
func GetInviteAbusePreview(c *gin.Context) {
	settings := model.CurrentInviteAbuseSettings()
	if raw := c.Query("threshold"); raw != "" {
		if err := operation_setting.ValidateBonusOption(operation_setting.InviteAbuseBanThresholdKey, raw); err != nil {
			common.ApiError(c, err)
			return
		}
		settings.Threshold, _ = strconv.Atoi(raw)
	}
	if raw := c.Query("min_redeem_quota"); raw != "" {
		if err := operation_setting.ValidateBonusOption(operation_setting.InviteAbuseBanMinRedeemQuotaKey, raw); err != nil {
			common.ApiError(c, err)
			return
		}
		settings.MinRedeemQuota, _ = strconv.ParseInt(raw, 10, 64)
	}
	if raw := c.Query("exempt_paid_inviter"); raw != "" {
		if err := operation_setting.ValidateBonusOption(operation_setting.InviteAbuseBanExemptPaidInviterKey, raw); err != nil {
			common.ApiError(c, err)
			return
		}
		settings.ExemptPaidInviter = raw == "true"
	}
	preview, err := model.PreviewInviteAbuse(settings)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, preview)
}
