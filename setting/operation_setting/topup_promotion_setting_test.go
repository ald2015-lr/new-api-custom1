package operation_setting

import (
	"errors"
	"regexp"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// setTopUpPromotionQuotaUnit sets QuotaPerUnit and the display type for one
// test and restores both afterwards.
func setTopUpPromotionQuotaUnit(t *testing.T, quotaPerUnit float64, displayType string) {
	t.Helper()
	previousQuotaPerUnit := common.QuotaPerUnit
	previousDisplayType := GetGeneralSetting().QuotaDisplayType
	common.QuotaPerUnit = quotaPerUnit
	GetGeneralSetting().QuotaDisplayType = displayType
	t.Cleanup(func() {
		common.QuotaPerUnit = previousQuotaPerUnit
		GetGeneralSetting().QuotaDisplayType = previousDisplayType
	})
}

// The shared selection fixture and vectors (SPEC 8.7); the web lane runs the
// same table.
const topUpPromotionVectorFixture = `[
  {"id": "a1", "name": "Double 12", "enabled": true, "starts_at": 1000, "ends_at": 2000, "offers": [
    {"id": "o1", "kind": "bonus", "min_amount": 10,  "max_amount": 0, "rate": 0, "bonus": 1,  "once_per_user": false, "new_users_only": false},
    {"id": "o2", "kind": "bonus", "min_amount": 50,  "max_amount": 0, "rate": 0, "bonus": 5,  "once_per_user": false, "new_users_only": false},
    {"id": "o3", "kind": "bonus", "min_amount": 100, "max_amount": 0, "rate": 0, "bonus": 12, "once_per_user": false, "new_users_only": false},
    {"id": "o4", "kind": "bonus", "min_amount": 500, "max_amount": 0, "rate": 0, "bonus": 75, "once_per_user": false, "new_users_only": false}]},
  {"id": "a2", "name": "First top-up", "enabled": true, "starts_at": 0, "ends_at": 0, "offers": [
    {"id": "o5", "kind": "discount", "min_amount": 10, "max_amount": 0, "rate": 0.8, "bonus": 0, "once_per_user": false, "new_users_only": true}]},
  {"id": "a3", "name": "Tier 200 once", "enabled": true, "starts_at": 0, "ends_at": 0, "offers": [
    {"id": "o6", "kind": "discount", "min_amount": 200, "max_amount": 200, "rate": 0.85, "bonus": 0, "once_per_user": true, "new_users_only": false}]},
  {"id": "a4", "name": "Closed", "enabled": false, "starts_at": 0, "ends_at": 0, "offers": [
    {"id": "o7", "kind": "bonus", "min_amount": 10, "max_amount": 0, "rate": 0, "bonus": 100, "once_per_user": false, "new_users_only": false}]},
  {"id": "a5", "name": "Later", "enabled": true, "starts_at": 5000, "ends_at": 0, "offers": [
    {"id": "o8", "kind": "bonus", "min_amount": 10, "max_amount": 0, "rate": 0, "bonus": 100, "once_per_user": false, "new_users_only": false}]},
  {"id": "a6", "name": "Tier 300 once", "enabled": true, "starts_at": 0, "ends_at": 0, "offers": [
    {"id": "o9", "kind": "bonus", "min_amount": 300, "max_amount": 300, "rate": 0, "bonus": 30, "once_per_user": true, "new_users_only": false}]},
  {"id": "a7", "name": "Same value", "enabled": true, "starts_at": 1000, "ends_at": 2000, "offers": [
    {"id": "o10", "kind": "bonus", "min_amount": 500, "max_amount": 0, "rate": 0, "bonus": 75, "once_per_user": false, "new_users_only": false}]},
  {"id": "a8", "name": "Exact tie", "enabled": true, "starts_at": 0, "ends_at": 0, "offers": [
    {"id": "o11", "kind": "discount", "min_amount": 1000, "max_amount": 1000, "rate": 0.9251, "bonus": 0, "once_per_user": false, "new_users_only": false},
    {"id": "o12", "kind": "bonus", "min_amount": 1000, "max_amount": 1000, "rate": 0, "bonus": 74.9, "once_per_user": false, "new_users_only": false}]}
]`

func TestSelectTopUpPromotionVectors(t *testing.T) {
	setTopUpPromotionQuotaUnit(t, 500000, QuotaDisplayTypeUSD)
	var activities []TopUpPromotion
	require.NoError(t, common.UnmarshalJsonStr(topUpPromotionVectorFixture, &activities))
	amountDiscount := map[int]float64{100: 0.88, 300: 0.9, 1000: 0.95}

	cases := []struct {
		name       string
		now        int64
		provider   string
		oldUser    bool
		used       string
		amount     int64
		applied    string
		payRate    float64
		bonus      float64
		bonusQuota int
		noConfig   bool
	}{
		{name: "V1 below every threshold", now: 1500, provider: "epay", oldUser: true, amount: 9, applied: "-", payRate: 1},
		{name: "V2 disabled, not started and new-user offers skipped", now: 1500, provider: "epay", oldUser: true, amount: 10, applied: "o1", payRate: 1, bonus: 1, bonusQuota: 500000},
		{name: "V3 new user discount beats bonus", now: 1500, provider: "epay", amount: 10, applied: "o5", payRate: 0.8},
		{name: "V4 highest reached tier", now: 1500, provider: "epay", oldUser: true, amount: 60, applied: "o2", payRate: 1, bonus: 5, bonusQuota: 2500000},
		{name: "V5 discount worth more", now: 1500, provider: "epay", amount: 60, applied: "o5", payRate: 0.8},
		{name: "V6 tie with permanent: activity offer first", now: 1500, provider: "epay", oldUser: true, amount: 100, applied: "o3", payRate: 1, bonus: 12, bonusQuota: 6000000},
		{name: "V7 threshold", now: 1500, provider: "epay", oldUser: true, amount: 150, applied: "o3", payRate: 1, bonus: 12, bonusQuota: 6000000},
		{name: "V8 tier discount", now: 1500, provider: "epay", oldUser: true, amount: 200, applied: "o6", payRate: 0.85},
		{name: "V9 once-only used", now: 1500, provider: "epay", oldUser: true, used: "o6", amount: 200, applied: "o3", payRate: 1, bonus: 12, bonusQuota: 6000000},
		{name: "V10 above tier max", now: 1500, provider: "epay", oldUser: true, amount: 201, applied: "o3", payRate: 1, bonus: 12, bonusQuota: 6000000},
		{name: "V11 permanent beats restricted on tie", now: 1500, provider: "epay", oldUser: true, amount: 300, applied: "-", payRate: 0.9},
		{name: "V12 no permanent candidate on Stripe", now: 1500, provider: "stripe", oldUser: true, amount: 300, applied: "o9", payRate: 1, bonus: 30, bonusQuota: 15000000},
		{name: "V13 new user discount", now: 1500, provider: "epay", amount: 300, applied: "o5", payRate: 0.8},
		{name: "V14 tie: lower activity index", now: 1500, provider: "epay", oldUser: true, amount: 1000, applied: "o4", payRate: 1, bonus: 75, bonusQuota: 37500000},
		{name: "V15 end exclusive, exact tie: lower offer index", now: 2000, provider: "epay", oldUser: true, amount: 1000, applied: "o11", payRate: 0.9251},
		{name: "V16 discount excluded on Stripe", now: 2000, provider: "stripe", oldUser: true, amount: 1000, applied: "o12", payRate: 1, bonus: 74.9, bonusQuota: 37450000},
		{name: "V17 nothing live applies", now: 2000, provider: "epay", oldUser: true, amount: 60, applied: "-", payRate: 1},
		{name: "V18 not started", now: 999, provider: "epay", oldUser: true, amount: 60, applied: "-", payRate: 1},
		{name: "V19 start inclusive", now: 5000, provider: "epay", oldUser: true, amount: 10, applied: "o8", payRate: 1, bonus: 100, bonusQuota: 50000000},
		{name: "V20 Stripe skips discount", now: 1500, provider: "stripe", amount: 60, applied: "o2", payRate: 1, bonus: 5, bonusQuota: 2500000},
		{name: "V21 legacy Stripe quote factor", now: 2000, provider: "stripe", oldUser: true, used: "o9", amount: 300, applied: "-", payRate: 0.9},
		{name: "V22 permanent discount only", now: 2000, provider: "epay", oldUser: true, used: "o9", amount: 300, applied: "-", payRate: 0.9},
		{name: "V23 new user discount", now: 1500, provider: "epay", amount: 200, applied: "o5", payRate: 0.8},
		{name: "V24 nothing configured", now: 1500, provider: "epay", oldUser: true, amount: 300, applied: "-", payRate: 0.9, noConfig: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			history := TopUpPromotionHistory{HasSuccessfulTopUp: tc.oldUser, UsedOfferIds: map[string]bool{}}
			if tc.used != "" {
				history.UsedOfferIds[tc.used] = true
			}
			list := activities
			if tc.noConfig {
				list = nil
			}
			selection := SelectTopUpPromotion(list, tc.amount, tc.provider, tc.now, history, amountDiscount)
			assert.Equal(t, tc.payRate, selection.PayRate)
			assert.Equal(t, tc.bonusQuota, selection.BonusQuota())
			if tc.applied == "-" {
				assert.Nil(t, selection.Applied)
				return
			}
			require.NotNil(t, selection.Applied)
			assert.Equal(t, tc.applied, selection.Applied.Offer.Id)
			assert.Equal(t, tc.bonus, selection.Applied.Offer.Bonus)
		})
	}
}

// An offer whose bonus does not convert to wallet quota (below half a token in
// TOKENS display) is skipped, and the next best offer applies.
func TestSelectTopUpPromotionSkipsBonusWithoutQuota(t *testing.T) {
	setTopUpPromotionQuotaUnit(t, 500000, QuotaDisplayTypeTokens)
	activities := []TopUpPromotion{{Id: "a1", Name: "Tokens", Enabled: true, Offers: []TopUpPromotionOffer{
		{Id: "o1", Kind: TopUpPromotionKindBonus, MinAmount: 1, Bonus: 0.4},
		{Id: "o2", Kind: TopUpPromotionKindBonus, MinAmount: 1, Bonus: 2.5},
		{Id: "o3", Kind: TopUpPromotionKindBonus, MinAmount: 1, Bonus: 0.2},
		{Id: "o4", Kind: TopUpPromotionKindBonus, MinAmount: 1, Bonus: 0.01},
	}}}
	selection := SelectTopUpPromotion(activities, 1000, "epay", 1, TopUpPromotionHistory{}, nil)
	require.NotNil(t, selection.Applied)
	assert.Equal(t, "o2", selection.Applied.Offer.Id)
	assert.Equal(t, 3, selection.BonusQuota())

	activities[0].Offers = activities[0].Offers[2:]
	selection = SelectTopUpPromotion(activities, 1000, "epay", 1, TopUpPromotionHistory{}, map[int]float64{1000: 1.2})
	assert.Nil(t, selection.Applied)
	assert.Equal(t, 1.2, selection.PayRate, "a misconfigured amount_discount keeps today's factor")
}

func TestNormalizeTopUpPromotionsInput(t *testing.T) {
	setTopUpPromotionQuotaUnit(t, 500000, QuotaDisplayTypeUSD)
	value, err := NormalizeTopUpPromotionsInput(`[{"name":"  Double 12 ","enabled":true,"starts_at":1765497600,"ends_at":1765584000,"offers":[
		{"kind":"bonus","min_amount":10,"rate":0.5,"bonus":1.5},
		{"id":"0a1b2c3d4e5f6a7b","kind":"discount","min_amount":100,"max_amount":100,"rate":0.8,"bonus":3,"once_per_user":true,"user_status":"used"}]}]`)
	require.NoError(t, err)

	idPattern := regexp.MustCompile(`"id":"([0-9a-f]{16})"`)
	ids := idPattern.FindAllStringSubmatch(value, -1)
	require.Len(t, ids, 3)
	assert.Equal(t, "0a1b2c3d4e5f6a7b", ids[2][1], "a supplied id is kept")
	assert.NotEqual(t, ids[0][1], ids[1][1])
	expected := `[{"id":"` + ids[0][1] + `","name":"Double 12","enabled":true,"starts_at":1765497600,"ends_at":1765584000,"offers":[` +
		`{"id":"` + ids[1][1] + `","kind":"bonus","min_amount":10,"max_amount":0,"rate":0,"bonus":1.5,"once_per_user":false,"new_users_only":false},` +
		`{"id":"0a1b2c3d4e5f6a7b","kind":"discount","min_amount":100,"max_amount":100,"rate":0.8,"bonus":0,"once_per_user":true,"new_users_only":false}]}]`
	assert.Equal(t, expected, value)

	// The stored form validates, loads and round-trips unchanged.
	require.NoError(t, ValidateTopUpPromotionsOption(value))
	again, err := NormalizeTopUpPromotionsInput(value)
	require.NoError(t, err)
	assert.Equal(t, value, again)

	empty, err := NormalizeTopUpPromotionsInput(" ")
	require.NoError(t, err)
	assert.Equal(t, "[]", empty)
}

func TestTopUpPromotionsValidation(t *testing.T) {
	setTopUpPromotionQuotaUnit(t, 500000, QuotaDisplayTypeUSD)
	const id1, id2 = "1111111111111111", "2222222222222222"
	offer := func(fields string) string {
		return `[{"id":"` + id1 + `","name":"P","enabled":true,"offers":[{"id":"` + id2 + `",` + fields + `}]}]`
	}
	tooMany := "["
	for i := range MaxTopUpPromotions + 1 {
		if i > 0 {
			tooMany += ","
		}
		tooMany += `{"name":"P","offers":[{"kind":"bonus","min_amount":1,"bonus":1}]}`
	}
	tooMany += "]"
	offerParams := map[string]any{"index": 1, "offer": 1}
	cases := []struct {
		name   string
		value  string
		key    string
		params map[string]any
	}{
		{name: "object", value: `{"name":"P"}`, key: "Top-up promotions must be a JSON array of promotions"},
		{name: "wrong field type", value: `[{"name":1}]`, key: "Top-up promotions must be a JSON array of promotions"},
		{name: "too many", value: tooMany, key: "At most {{max}} top-up promotions are allowed", params: map[string]any{"max": MaxTopUpPromotions}},
		{name: "duplicate id", value: `[{"id":"` + id1 + `","name":"P","offers":[{"id":"` + id1 + `","kind":"bonus","min_amount":1,"bonus":1}]}]`, key: "Promotion and offer ids must be unique"},
		{name: "missing stored id", value: `[{"name":"P","offers":[{"id":"` + id2 + `","kind":"bonus","min_amount":1,"bonus":1}]}]`, key: "Promotion {{index}}: invalid id", params: map[string]any{"index": 1}},
		{name: "upper-case id", value: `[{"id":"ABCDEF0123456789","name":"P","offers":[]}]`, key: "Promotion {{index}}: invalid id", params: map[string]any{"index": 1}},
		{name: "blank name", value: `[{"id":"` + id1 + `","name":"  ","offers":[]}]`, key: "Promotion {{index}}: the name must be 1 to 64 characters", params: map[string]any{"index": 1}},
		{name: "end before start", value: `[{"id":"` + id1 + `","name":"P","starts_at":200,"ends_at":100,"offers":[]}]`, key: "Promotion {{index}}: start and end must be valid times, and the end must be later than the start", params: map[string]any{"index": 1}},
		{name: "time out of range", value: `[{"id":"` + id1 + `","name":"P","ends_at":4102444801,"offers":[]}]`, key: "Promotion {{index}}: start and end must be valid times, and the end must be later than the start", params: map[string]any{"index": 1}},
		{name: "no offers", value: `[{"id":"` + id1 + `","name":"P","offers":[]}]`, key: "Promotion {{index}} must have 1 to {{max}} offers", params: map[string]any{"index": 1, "max": MaxTopUpPromotionOffers}},
		{name: "offer id", value: `[{"id":"` + id1 + `","name":"P","offers":[{"id":"x","kind":"bonus","min_amount":1,"bonus":1}]}]`, key: "Promotion {{index}}, offer {{offer}}: invalid id", params: offerParams},
		{name: "kind", value: offer(`"kind":"cashback","min_amount":1,"bonus":1`), key: "Promotion {{index}}, offer {{offer}}: the type must be discount or bonus", params: offerParams},
		{name: "fractional min", value: offer(`"kind":"bonus","min_amount":10.5,"bonus":1`), key: "Promotion {{index}}, offer {{offer}}: the minimum amount must be an integer from 1 to {{max}}", params: map[string]any{"index": 1, "offer": 1, "max": int64(MaxTopUpPromotionAmount)}},
		{name: "zero min", value: offer(`"kind":"bonus","min_amount":0,"bonus":1`), key: "Promotion {{index}}, offer {{offer}}: the minimum amount must be an integer from 1 to {{max}}", params: map[string]any{"index": 1, "offer": 1, "max": int64(MaxTopUpPromotionAmount)}},
		{name: "max below min", value: offer(`"kind":"bonus","min_amount":50,"max_amount":49,"bonus":1`), key: "Promotion {{index}}, offer {{offer}}: the maximum amount must be 0 or an integer from the minimum amount to {{max}}", params: map[string]any{"index": 1, "offer": 1, "max": int64(MaxTopUpPromotionAmount)}},
		{name: "rate 1", value: offer(`"kind":"discount","min_amount":1,"rate":1`), key: "Promotion {{index}}, offer {{offer}}: the discount rate must be greater than 0 and less than 1, with at most 4 decimal places", params: offerParams},
		{name: "rate 5 decimals", value: offer(`"kind":"discount","min_amount":1,"rate":0.12345`), key: "Promotion {{index}}, offer {{offer}}: the discount rate must be greater than 0 and less than 1, with at most 4 decimal places", params: offerParams},
		{name: "bonus 3 decimals", value: offer(`"kind":"bonus","min_amount":1,"bonus":1.005`), key: "Promotion {{index}}, offer {{offer}}: the bonus must be greater than 0 with at most 2 decimal places, and its quota must not exceed {{max}}", params: map[string]any{"index": 1, "offer": 1, "max": common.MaxWalletQuota}},
		{name: "bonus above wallet quota", value: offer(`"kind":"bonus","min_amount":1,"bonus":20000000000`), key: "Promotion {{index}}, offer {{offer}}: the bonus must be greater than 0 with at most 2 decimal places, and its quota must not exceed {{max}}", params: map[string]any{"index": 1, "offer": 1, "max": common.MaxWalletQuota}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateTopUpPromotionsOption(tc.value)
			var message *common.Message
			require.True(t, errors.As(err, &message), "error: %v", err)
			assert.Equal(t, tc.key, message.Key)
			assert.Equal(t, tc.params, message.Params)
		})
	}

	// In TOKENS display a bonus is in tokens: 0.01 token is no quota.
	GetGeneralSetting().QuotaDisplayType = QuotaDisplayTypeTokens
	require.Error(t, ValidateTopUpPromotionsOption(offer(`"kind":"bonus","min_amount":1,"bonus":0.01`)))
	require.NoError(t, ValidateTopUpPromotionsOption(offer(`"kind":"bonus","min_amount":1,"bonus":20000000000`)))
}

// A stored value that fails to load leaves the previous promotions in effect.
func TestLoadTopUpPromotionsKeepsPreviousOnError(t *testing.T) {
	previous := topUpPromotionsCurrent.Load()
	t.Cleanup(func() { topUpPromotionsCurrent.Store(previous) })

	LoadTopUpPromotions(`[{"id":"1111111111111111","name":"P","enabled":true,"starts_at":100,"ends_at":200,"offers":[{"id":"2222222222222222","kind":"bonus","min_amount":1,"max_amount":0,"rate":0,"bonus":1,"once_per_user":false,"new_users_only":false}]}]`)
	require.Len(t, LiveTopUpPromotions(100), 1)
	assert.Empty(t, LiveTopUpPromotions(200))

	LoadTopUpPromotions(`[{"name":"no ids"}]`)
	assert.Len(t, LiveTopUpPromotions(150), 1)
}
