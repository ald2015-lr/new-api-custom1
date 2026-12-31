package billing_setting

import (
	"fmt"
	"math"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSmokeTestTaskExprValidatesDeclaredUsageVectors(t *testing.T) {
	videoSchema := map[string]jsplugin.UsageFieldSchema{
		"seconds": {Type: "number", Unit: "second"},
		"mode":    {Enum: []string{"std", "pro"}},
		"quality": {Enum: []string{"sd", "hd"}},
	}

	tests := []struct {
		name          string
		schema        map[string]jsplugin.UsageFieldSchema
		expression    string
		expectedError string
	}{
		{
			name:          "fixed prices are not task usage prices",
			schema:        videoSchema,
			expression:    `true ? tier("normal", u("seconds") * 0.4) : tier("fixed", fixed(0.01))`,
			expectedError: "fixed pricing is not supported for task usage expressions",
		},
		{
			// Tasks have no token counts: the expression would bill 0.
			name:          "token counts are not task usage prices",
			schema:        videoSchema,
			expression:    `tier("base", u("seconds") * 0.4 + (len > 1000 ? c * 8 : 0))`,
			expectedError: "task usage expressions cannot read chat request quantities",
		},
		{
			// image_count is the chat request's image count: a task would read 1.
			name:          "image count is not a task usage price",
			schema:        map[string]jsplugin.UsageFieldSchema{"image_count": {Type: "number", Unit: "count"}},
			expression:    `tier("images", image_count * 0.04)`,
			expectedError: "task usage expressions cannot read chat request quantities",
		},
		{
			name:       "task image counts come from usage facts",
			schema:     map[string]jsplugin.UsageFieldSchema{"image_count": {Type: "number", Unit: "count"}},
			expression: `tier("images", u("image_count") * 0.04)`,
		},
		{
			name:       "declared numeric and enum facts",
			schema:     videoSchema,
			expression: `u("mode") == "pro" ? tier("pro", u("seconds") * 0.8) : tier("std", u("seconds") * 0.4)`,
		},
		{
			name:          "undeclared literal key",
			schema:        videoSchema,
			expression:    `tier("base", u("clips") * 0.1)`,
			expectedError: `usage key "clips" is not declared`,
		},
		{
			name:          "negative duration boundary",
			schema:        videoSchema,
			expression:    fmt.Sprintf(`u("seconds") == %d ? -1 : 0`, relaycommon.MaxTaskDurationSeconds),
			expectedError: "result must be finite and non-negative",
		},
		{
			name:          "negative at the long recording limit",
			schema:        map[string]jsplugin.UsageFieldSchema{"seconds": {Type: "number", Unit: "second", MaxSeconds: 43200}},
			expression:    `u("seconds") == 43200 ? -1 : 0`,
			expectedError: "result must be finite and non-negative",
		},
		{
			name:          "negative count boundary",
			schema:        map[string]jsplugin.UsageFieldSchema{"clips": {Type: "number", Unit: "count"}},
			expression:    fmt.Sprintf(`u("clips") == %d ? -1 : 0`, dto.MaxImageN),
			expectedError: "result must be finite and non-negative",
		},
		{
			name:          "negative token boundary",
			schema:        map[string]jsplugin.UsageFieldSchema{"tokens": {Type: "number", Unit: "token"}},
			expression:    fmt.Sprintf(`u("tokens") == %d ? -1 : 0`, common.MaxQuota),
			expectedError: "result must be finite and non-negative",
		},
		{
			name:          "negative credit boundary",
			schema:        map[string]jsplugin.UsageFieldSchema{"units": {Type: "number", Unit: "credit"}},
			expression:    fmt.Sprintf(`u("units") == %d ? -1 : 0`, common.MaxQuota),
			expectedError: "result must be finite and non-negative",
		},
		{
			name:          "negative enum combination",
			schema:        videoSchema,
			expression:    `u("mode") == "pro" && u("quality") == "hd" ? -1 : 0`,
			expectedError: "result must be finite and non-negative",
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			err := SmokeTestTaskExpr(testCase.expression, testCase.schema)
			if testCase.expectedError == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, testCase.expectedError)
		})
	}
}

func TestSmokeTestTaskExprCapsOversizedEnumProductsAtLastCombination(t *testing.T) {
	schema := make(map[string]jsplugin.UsageFieldSchema, 7)
	condition := ""
	for index := range 7 {
		schema[fmt.Sprintf("enum_%d", index)] = jsplugin.UsageFieldSchema{Enum: []string{"first", "middle", "last"}}
		if condition != "" {
			condition += " && "
		}
		condition += fmt.Sprintf(`u("enum_%d") == "last"`, index)
	}

	err := SmokeTestTaskExpr(condition+" ? -1 : 0", schema)
	require.ErrorContains(t, err, "result must be finite and non-negative")
}

func TestSmokeTestExprRejectsTaskUsageWithoutSchema(t *testing.T) {
	err := SmokeTestExpr(`u("mode") == "std" ? 1 : 2`)
	require.Error(t, err)
	assert.ErrorContains(t, err, "mode")
	assert.ErrorContains(t, err, "no task plugin usage schema")

	require.NoError(t, SmokeTestExpr(`tier("base", p * 2 + c * 8)`))
}

func TestNovelAIPricingDefaultsFollowTheExchangeRateUntilSaved(t *testing.T) {
	previousRate := operation_setting.USDExchangeRate
	t.Cleanup(func() {
		operation_setting.USDExchangeRate = previousRate
		ResetNovelAIPricingForTest()
	})
	ResetNovelAIPricingForTest()

	yuan := map[string]float64{
		"unlimited_image": 0.02, "v5_medium_image": 0.06, "v5_image": 0.10, "v5_long_image": 0.12,
		"precise_reference": 0.12, "upscale": 0.09, "anlas": 0.0225,
	}
	for _, rate := range []float64{7.3, 7, 1} {
		operation_setting.USDExchangeRate = rate
		var stored map[string]any
		require.NoError(t, common.UnmarshalJsonStr(NovelAIPricingJSON(), &stored))
		assert.Equal(t, true, stored["enabled"])
		assert.Equal(t, 0.8, stored["min_group_ratio"])
		assert.Equal(t, true, stored["edits_free_on_opus"])
		assert.Equal(t, false, stored["free_only"], "Anlas allowed by default: an upgrade changes nothing")
		for field, cny := range yuan {
			assert.InDelta(t, cny, stored[field].(float64)*rate, 1e-12, "%s at %g", field, rate)
		}
		assert.Len(t, stored, 11, "every member is shown before the table is saved")
	}
	// A rate that is not a positive number converts at the fallback rate.
	for _, rate := range []float64{0, -1, math.NaN(), math.Inf(1)} {
		operation_setting.USDExchangeRate = rate
		assert.InDelta(t, 0.02/7.3, GetNovelAIPricing().UnlimitedImage, 1e-15)
	}

	// Once saved, the stored USD prices apply whatever the rate.
	operation_setting.USDExchangeRate = 7.3
	LoadNovelAIPricing(`{"enabled":false,"unlimited_image":0.01,"v5_medium_image":0.02,"v5_image":0.03,"v5_long_image":0.04,"precise_reference":0.05,"upscale":0.06,"anlas":0.001,"min_group_ratio":0.5,"edits_free_on_opus":false}`)
	operation_setting.USDExchangeRate = 1
	assert.Equal(t, NovelAIPricing{UnlimitedImage: 0.01, V5MediumImage: 0.02, V5Image: 0.03, V5LongImage: 0.04, PreciseReference: 0.05, Upscale: 0.06, Anlas: 0.001, MinGroupRatio: 0.5}, GetNovelAIPricing())

	// An invalid stored value leaves the table in effect.
	LoadNovelAIPricing(`{"anlas":0}`)
	assert.Equal(t, 0.001, GetNovelAIPricing().Anlas)
	LoadNovelAIPricing(`not json`)
	assert.Equal(t, 0.01, GetNovelAIPricing().UnlimitedImage)

	// The site default of "free allowance only" is saved with the table.
	LoadNovelAIPricing(`{"free_only":true}`)
	assert.True(t, GetNovelAIPricing().FreeOnly)
}

// A token's NovelAI Anlas choice decides whether its NovelAI requests use the
// free allowance only; a token that follows the site, or holds a value no
// token can be saved with, takes the site default.
func TestNovelAIPricingFreeOnlyFor(t *testing.T) {
	for _, tc := range []struct {
		choice   string
		siteFree bool
		want     bool
	}{
		{common.TokenNovelAIAnlasSite, false, false},
		{common.TokenNovelAIAnlasSite, true, true},
		{common.TokenNovelAIAnlasFreeOnly, false, true},
		{common.TokenNovelAIAnlasAllow, true, false},
		{"bogus", true, true},
		{"bogus", false, false},
	} {
		assert.Equal(t, tc.want, NovelAIPricing{FreeOnly: tc.siteFree}.FreeOnlyFor(tc.choice), "%q with the site default %t", tc.choice, tc.siteFree)
	}
}

func TestNovelAIPricingValidation(t *testing.T) {
	t.Cleanup(ResetNovelAIPricingForTest)
	ResetNovelAIPricingForTest()
	for _, tc := range []struct {
		name, value, key string
		params           map[string]any
	}{
		{name: "partial table keeps the defaults", value: `{"enabled":false,"v5_image":0.02}`},
		{name: "empty object", value: ` {} `},
		{name: "caps are inclusive", value: `{"unlimited_image":5,"anlas":0.5,"min_group_ratio":1}`},
		{name: "zero floor", value: `{"min_group_ratio":0}`},
		{name: "array", value: `[]`, key: "The NovelAI price table must be a JSON object"},
		{name: "empty", value: ``, key: "The NovelAI price table must be a JSON object"},
		{name: "null", value: `null`, key: "The NovelAI price table must be a JSON object"},
		{name: "wrong member type", value: `{"anlas":"0.01"}`, key: "The NovelAI price table must be a JSON object"},
		{name: "free_only not a boolean", value: `{"free_only":"yes"}`, key: "The NovelAI price table must be a JSON object"},
		{name: "zero price", value: `{"upscale":0}`, key: "The NovelAI price {{field}} must be greater than 0 and at most {{max}} USD", params: map[string]any{"field": "upscale", "max": 5.0}},
		{name: "negative price", value: `{"precise_reference":-0.01}`, key: "The NovelAI price {{field}} must be greater than 0 and at most {{max}} USD", params: map[string]any{"field": "precise_reference", "max": 5.0}},
		{name: "item above cap", value: `{"v5_long_image":5.01}`, key: "The NovelAI price {{field}} must be greater than 0 and at most {{max}} USD", params: map[string]any{"field": "v5_long_image", "max": 5.0}},
		{name: "anlas above cap", value: `{"anlas":0.51}`, key: "The NovelAI price {{field}} must be greater than 0 and at most {{max}} USD", params: map[string]any{"field": "anlas", "max": 0.5}},
		{name: "floor below 0", value: `{"min_group_ratio":-0.1}`, key: "The NovelAI minimum group ratio must be between 0 and 1"},
		{name: "floor above 1", value: `{"min_group_ratio":1.5}`, key: "The NovelAI minimum group ratio must be between 0 and 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateNovelAIPricingJSON(tc.value)
			if tc.key == "" {
				require.NoError(t, err)
				return
			}
			var message *common.Message
			require.ErrorAs(t, err, &message)
			assert.Equal(t, tc.key, message.Key)
			assert.Equal(t, tc.params, message.Params)
		})
	}

	// A save stores every member, the submitted ones over the table in effect.
	LoadNovelAIPricing(`{"anlas":0.004,"min_group_ratio":0.9}`)
	normalized, err := NormalizeNovelAIPricingJSON(`{"enabled":false,"upscale":0.02}`)
	require.NoError(t, err)
	stored, err := ParseNovelAIPricing(normalized)
	require.NoError(t, err)
	want := DefaultNovelAIPricing()
	want.Enabled, want.Upscale, want.Anlas, want.MinGroupRatio = false, 0.02, 0.004, 0.9
	assert.Equal(t, want, stored)
	_, err = NormalizeNovelAIPricingJSON(`{"upscale":6}`)
	require.Error(t, err)
}

func TestNovelAIBilledGroupRatioFloor(t *testing.T) {
	for _, tc := range []struct{ ratio, floor, want float64 }{
		{0, 0.8, 0},
		{0.5, 0.8, 0.8},
		{0.8, 0.8, 0.8},
		{1, 0.8, 1},
		{2.5, 0.8, 2.5},
		{-1, 0.8, 0.8},
		{math.NaN(), 0.8, 0.8},
		{0.3, 0, 0.3},
		{0.3, 1, 1},
	} {
		assert.Equal(t, tc.want, BilledGroupRatio(tc.ratio, tc.floor), "ratio %g floor %g", tc.ratio, tc.floor)
		assert.Equal(t, tc.want, NovelAIPricing{MinGroupRatio: tc.floor}.BilledGroupRatio(tc.ratio))
	}
}

func TestNovelAIModelImagePriceAndItems(t *testing.T) {
	table := NovelAIPricing{UnlimitedImage: 1, V5MediumImage: 2, V5Image: 3, V5LongImage: 4, PreciseReference: 5, Upscale: 6, Anlas: 0.1, MinGroupRatio: 0.7, EditsFreeOnOpus: true}
	for model, want := range map[string]float64{
		"nai-diffusion-4-5-full":                 1,
		"nai-diffusion-4-5-curated-inpainting":   1,
		"nai-diffusion-3":                        1,
		"nai-diffusion-furry-3":                  1,
		"nai-diffusion-5-full-medium":            2,
		"nai-diffusion-5-full-medium-inpainting": 2,
		"nai-diffusion-5-full":                   4,
		"nai-diffusion-5-curated":                4,
		"nai-diffusion-5-full-inpainting":        4,
	} {
		price, ok := table.ModelImagePrice(model)
		assert.True(t, ok, model)
		assert.Equal(t, want, price, model)
		assert.True(t, IsNovelAIModel(model), model)
	}
	for _, model := range []string{"gpt-image-1", "nai", "NAI-DIFFUSION-3", "my-nai-diffusion-3"} {
		_, ok := table.ModelImagePrice(model)
		assert.False(t, ok, model)
		assert.False(t, IsNovelAIModel(model), model)
	}
	// The page floors the group prices, and needs nothing else of the table.
	assert.Equal(t, NovelAIPublicPricing{UnlimitedImage: 1, V5MediumImage: 2, V5Image: 3, V5LongImage: 4, PreciseReference: 5, Upscale: 6, Anlas: 0.1, MinGroupRatio: 0.7}, table.Public())

	// Item notes are console message keys that never name Anlas.
	for kind, key := range map[string]string{
		NovelAIItemUnlimitedImage:   "Image ×{{count}}",
		NovelAIItemV5MediumImage:    "V5 Medium image ×{{count}}",
		NovelAIItemV5Image:          "V5 image ×{{count}}",
		NovelAIItemV5LongImage:      "V5 image (24 steps or more) ×{{count}}",
		NovelAIItemPreciseReference: "Precise Reference ×{{count}}",
		NovelAIItemUpscale:          "Upscale ×{{count}}",
		NovelAIItemExtraImage:       "Extra image ×{{count}}",
		NovelAIItemFullPriceImage:   "Full-price image ×{{count}}",
		NovelAIItemVibe:             "Extra vibe reference ×{{count}}",
		NovelAIItemHD:               "HD ×{{count}}",
	} {
		item := NovelAIBillItem(kind, 2, 0.5, 30)
		require.NotNil(t, item.Note, kind)
		assert.Equal(t, key, item.Note.Key)
		assert.Equal(t, map[string]any{"count": 2}, item.Note.Params)
		assert.NotContains(t, item.Note.Error(), "Anlas")
		assert.Equal(t, relaycommon.ProviderBillItem{Kind: kind, Count: 2, UnitUSD: 0.5, Anlas: 30, Note: item.Note}, item)
		assert.Equal(t, "1", item.USD().String())
	}
	assert.Nil(t, NovelAIBillItem("internal", 1, 0.1, 0).Note)
}
