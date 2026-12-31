package controller

import (
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/geminifreekey"
	"github.com/QuantumNous/new-api/relaykit/dto"

	"github.com/gin-gonic/gin"
)

// geminiFreeKeyModelUsage leaves the used amounts out for a reader who may not
// see the totals of the site; the cooldown tells him that a day is used up.
type geminiFreeKeyModelUsage struct {
	Model          string `json:"model"`
	RPMUsed        *int   `json:"rpm_used,omitempty"`
	RPMLimit       int    `json:"rpm_limit"`
	TPMUsed        *int   `json:"tpm_used,omitempty"`
	TPMLimit       int    `json:"tpm_limit"`
	RPDUsed        *int   `json:"rpd_used,omitempty"`
	RPDLimit       int    `json:"rpd_limit"`
	CooldownUntil  int64  `json:"cooldown_until"`
	CooldownReason string `json:"cooldown_reason"`
}

type geminiFreeKeyKeyUsage struct {
	Index          int                       `json:"index"`
	KeyHint        string                    `json:"key_hint"`
	Enabled        bool                      `json:"enabled"`
	CooldownUntil  int64                     `json:"cooldown_until"`
	CooldownReason string                    `json:"cooldown_reason"`
	Models         []geminiFreeKeyModelUsage `json:"models"`
}

type geminiFreeKeyUsageResponse struct {
	Enabled     bool                    `json:"enabled"`
	Timezone    string                  `json:"timezone"`
	NextResetAt int64                   `json:"next_reset_at"`
	Keys        []geminiFreeKeyKeyUsage `json:"keys"`
}

// GetGeminiFreeKeyUsage reports, for administrators, how much of the free
// tier's limits each key of a Gemini channel used, per model: the models the
// channel serves and any other the key used today. Times are Unix seconds, 0
// for none; a key shows only its last four characters.
func GetGeminiFreeKeyUsage(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id <= 0 {
		common.ApiErrorT(c, "Invalid channel ID")
		return
	}
	channel, err := model.GetChannelById(id, true)
	if err != nil {
		common.ApiErrorT(c, "Channel does not exist")
		return
	}
	limiter := geminifreekey.Default()
	response := geminiFreeKeyUsageResponse{
		Timezone:    geminifreekey.Timezone,
		NextResetAt: geminifreekey.NextReset(limiter.Now()).Unix(),
		Keys:        []geminiFreeKeyKeyUsage{},
	}
	if channel.Type != constant.ChannelTypeGemini {
		common.ApiSuccess(c, response)
		return
	}
	var settings dto.ChannelOtherSettings
	if channel.OtherSettings != "" {
		_ = common.UnmarshalJsonStr(channel.OtherSettings, &settings)
	}
	response.Enabled = settings.GeminiFreeKeyEnabled

	var keys []geminifreekey.Key
	enabled := map[int]bool{}
	if channel.ChannelInfo.IsMultiKey {
		for i, key := range channel.GetKeys() {
			keys = append(keys, geminifreekey.Key{Index: i, Secret: key})
			status, ok := channel.ChannelInfo.MultiKeyStatusList[i]
			enabled[i] = !ok || status == common.ChannelStatusEnabled
		}
	} else if channel.Key != "" {
		keys = append(keys, geminifreekey.Key{Index: 0, Secret: channel.Key})
		enabled[0] = channel.Status == common.ChannelStatusEnabled
	}
	var mapping map[string]string
	if raw := channel.GetModelMapping(); raw != "" {
		_ = common.UnmarshalJsonStr(raw, &mapping)
	}
	var upstreamModels []string
	for _, name := range channel.GetModels() {
		if mapped := mapping[name]; mapped != "" {
			name = mapped
		}
		upstreamModels = append(upstreamModels, name)
	}

	unix := func(t time.Time) int64 {
		if t.IsZero() {
			return 0
		}
		return t.Unix()
	}
	totals := canSeeSiteTotals(c)
	for _, usage := range limiter.Usage(keys, settings.EffectiveGeminiFreeKeyModelLimits(), upstreamModels) {
		entry := geminiFreeKeyKeyUsage{
			Index:          usage.Key.Index,
			KeyHint:        geminifreekey.KeyHint(usage.Key.Secret),
			Enabled:        enabled[usage.Key.Index],
			CooldownUntil:  unix(usage.CooldownUntil),
			CooldownReason: string(usage.CooldownReason),
			Models:         []geminiFreeKeyModelUsage{},
		}
		for _, used := range usage.Models {
			view := geminiFreeKeyModelUsage{
				Model:          used.Model,
				RPMLimit:       used.Limits.RPM,
				TPMLimit:       used.Limits.TPM,
				RPDLimit:       used.Limits.RPD,
				CooldownUntil:  unix(used.CooldownUntil),
				CooldownReason: string(used.CooldownReason),
			}
			if totals {
				view.RPMUsed, view.TPMUsed, view.RPDUsed = &used.RPMUsed, &used.TPMUsed, &used.RPDUsed
			} else if used.CooldownUntil.IsZero() && used.Limits.RPD > 0 && used.RPDUsed >= used.Limits.RPD {
				view.CooldownUntil, view.CooldownReason = response.NextResetAt, string(geminifreekey.ReasonDay)
			}
			entry.Models = append(entry.Models, view)
		}
		response.Keys = append(response.Keys, entry)
	}
	common.ApiSuccess(c, response)
}
