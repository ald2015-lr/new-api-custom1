package controller

import (
	"strconv"

	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/gin-gonic/gin"
)

// UpdateModelSquareOptions saves the Model Square display options that one
// save of the settings card changed, all of them or none
// (model.UpdateOptionsBulk). Saved one option per request, the card showed a
// toast per option and the refetched system options reset the switches not
// saved yet. Other options are refused: PUT /api/option/ checks some of them
// before saving.
func UpdateModelSquareOptions(c *gin.Context) {
	values, ok := decodeOptionGroup(c, operation_setting.IsModelSquareOptionKey)
	if !ok {
		return
	}
	for key, text := range values {
		// The settings page shows a stored switch as on only for "true" or
		// "1", so every spelling strconv.ParseBool accepts ("True", "t", "0"
		// …) is stored as "true" or "false" and the card shows what the model
		// square applies. Other values are left for the validator to refuse.
		if operation_setting.IsModelSquareSwitchKey(key) {
			if enabled, err := strconv.ParseBool(text); err == nil {
				values[key] = strconv.FormatBool(enabled)
			}
		}
	}
	saveOptionGroup(c, values)
}
