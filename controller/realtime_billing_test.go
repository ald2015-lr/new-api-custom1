package controller

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/QuantumNous/new-api/tokenkit"

	"github.com/bytedance/gopkg/util/gopool"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

const (
	realtimeByRatio  = "realtime-ratio"
	realtimeByPrice  = "realtime-price"
	realtimeByTokens = "realtime-tokens"

	// What one answered response of the fake upstream costs, by ratios
	// ((100 + 50*4 + 20*10 + 10*10*2) * 2) and by the expression
	// ((120*2 + 60*8) USD per million). A session by price costs realtimePrice.
	realtimeRatioCost, realtimeTokenCost, realtimePrice = 1400, 360, 5000

	// Instructions for the fake upstream.
	breakBeforeTheAnswer, stopInTheAnswer, breakAfterTheAnswer = "break before the answer", "stop in the answer", "break after the answer"
)

// realtimeBilling is a gateway with one Realtime channel in front of a fake
// upstream, which answers a response.create with a response.done and, told so by
// its instructions, breaks the connection before or after that, or stops in the
// middle.
type realtimeBilling struct {
	db      *gorm.DB
	answers atomic.Int32 // of the upstream
	gateway string
	ended   chan struct{} // one value for each session the gateway has settled
	users   int
}

func newRealtimeBilling(t *testing.T, kind, dsn string) *realtimeBilling {
	t.Helper()
	require.NoError(t, i18n.Init())
	billing := &realtimeBilling{db: modelManagementDB(t, kind, dsn), ended: make(chan struct{}, 1)}
	require.NoError(t, billing.db.AutoMigrate(&model.Token{}, &model.Log{}, &model.SubscriptionPlan{}, &model.UserSubscription{}, &model.SubscriptionPreConsumeRecord{}, &model.ChannelQuotaLimit{}))
	previousBatch, previousLogs, previousUnit, previousRemind := common.BatchUpdateEnabled, common.LogConsumeEnabled, common.QuotaPerUnit, common.QuotaRemindEnabled
	common.BatchUpdateEnabled, common.LogConsumeEnabled, common.QuotaPerUnit, common.QuotaRemindEnabled = false, true, 500000, false
	previousGroups := ratio_setting.GroupRatio2JSONString()
	t.Cleanup(func() {
		assert.Eventually(t, func() bool { return gopool.WorkerCount() == 0 }, 3*time.Second, 10*time.Millisecond, "nothing of a session stays behind")
		common.BatchUpdateEnabled, common.LogConsumeEnabled, common.QuotaPerUnit, common.QuotaRemindEnabled = previousBatch, previousLogs, previousUnit, previousRemind
		require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(previousGroups))
	})
	require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"default":1}`))
	require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(`{"`+realtimeByRatio+`":2}`))
	require.NoError(t, ratio_setting.UpdateCompletionRatioByJSONString(`{"`+realtimeByRatio+`":4}`))
	require.NoError(t, ratio_setting.UpdateAudioRatioByJSONString(`{"`+realtimeByRatio+`":10}`))
	require.NoError(t, ratio_setting.UpdateAudioCompletionRatioByJSONString(`{"`+realtimeByRatio+`":2}`))
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{"`+realtimeByPrice+`":0.01}`))
	config.UpdateConfigFromMap(config.GlobalConfig.Get("billing_setting"), map[string]string{
		"billing_mode": `{"` + realtimeByTokens + `":"tiered_expr"}`,
		"billing_expr": `{"` + realtimeByTokens + `":"tier(\"base\", p * 2 + c * 8)"}`,
	})

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if !assert.NoError(t, err) {
			return
		}
		defer ws.Close()
		for {
			_, message, err := ws.ReadMessage()
			if err != nil {
				return
			}
			if strings.Contains(string(message), breakBeforeTheAnswer) {
				_ = ws.UnderlyingConn().Close()
				return
			}
			if ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.audio_transcript.delta","delta":"Hello"}`)) != nil {
				return
			}
			if strings.Contains(string(message), stopInTheAnswer) {
				continue
			}
			billing.answers.Add(1)
			if ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.done","response":{"usage":{"total_tokens":180,"input_tokens":120,"output_tokens":60,"input_token_details":{"text_tokens":100,"audio_tokens":20},"output_token_details":{"text_tokens":50,"audio_tokens":10}}}}`)) != nil {
				return
			}
			if strings.Contains(string(message), breakAfterTheAnswer) {
				_ = ws.UnderlyingConn().Close()
				return
			}
		}
	}))
	t.Cleanup(upstream.Close)
	models := strings.Join([]string{realtimeByRatio, realtimeByPrice, realtimeByTokens}, ",")
	channel := &model.Channel{Id: 1, Name: "realtime", Key: "test-only", Status: common.ChannelStatusEnabled, Type: constant.ChannelTypeOpenAI, Group: "default", Models: models, BaseURL: &upstream.URL}
	require.NoError(t, billing.db.Create(channel).Error)
	require.NoError(t, channel.AddAbilities(billing.db))

	engine := gin.New()
	engine.GET("/v1/realtime", middleware.TokenAuth(), middleware.Distribute(), func(c *gin.Context) {
		defer func() { billing.ended <- struct{}{} }()
		Relay(c, types.RelayFormatOpenAIRealtime)
	})
	server := httptest.NewServer(engine)
	t.Cleanup(server.Close)
	billing.gateway = "ws" + strings.TrimPrefix(server.URL, "http")
	return billing
}

// realtimeUser is what a user of realtimeBilling can spend.
type realtimeUser struct {
	wallet, tokenQuota, subscription int

	subscriptionOnly bool // its plan does not let the wallet add to it
}

type realtimeAccounts struct {
	wallet, subscription, token int // spent
	used, channel               int
	logged                      []int
}

// session runs one session: a response.create for each of the instructions,
// waiting for the answer to each, and then a client that leaves, unless the
// gateway has ended the session already.
func (b *realtimeBilling) session(t *testing.T, modelName string, can realtimeUser, instructions ...string) realtimeAccounts {
	t.Helper()
	b.users++
	user := &model.User{Id: b.users, Username: fmt.Sprintf("realtime-%d", b.users), AffCode: fmt.Sprint(b.users), Status: common.UserStatusEnabled, Group: "default", Quota: can.wallet, AuthVersion: 1}
	require.NoError(t, b.db.Create(user).Error)
	token := &model.Token{Id: b.users, UserId: user.Id, Key: fmt.Sprintf("realtimetoken%d", b.users), Status: common.TokenStatusEnabled, ExpiredTime: -1, RemainQuota: can.tokenQuota, UnlimitedQuota: can.tokenQuota == 0}
	require.NoError(t, b.db.Create(token).Error)
	if can.subscription > 0 {
		plan := &model.SubscriptionPlan{Id: b.users, Title: "Trial", DurationUnit: model.SubscriptionDurationYear, DurationValue: 1, TotalAmount: int64(can.subscription), AllowWalletOverflow: common.GetPointer(!can.subscriptionOnly)}
		require.NoError(t, b.db.Create(plan).Error)
		model.InvalidateSubscriptionPlanCache(plan.Id)
		require.NoError(t, b.db.Create(&model.UserSubscription{Id: b.users, UserId: user.Id, PlanId: plan.Id, AmountTotal: plan.TotalAmount, EndTime: time.Now().Unix() + 86400, Status: "active"}).Error)
	}
	var before model.Channel
	require.NoError(t, b.db.Take(&before, 1).Error)

	client, _, err := websocket.DefaultDialer.Dial(b.gateway+"/v1/realtime?model="+modelName, http.Header{"Authorization": {"Bearer sk-" + token.Key}})
	require.NoError(t, err)
	defer client.Close()
	for _, instruction := range instructions {
		if client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","response":{"instructions":"`+instruction+`"}}`)) != nil {
			break
		}
		for done := false; !done; {
			_, message, err := client.ReadMessage()
			done = err != nil || strings.Contains(string(message), "response.done") || instruction == stopInTheAnswer
		}
	}
	_ = client.Close()
	select {
	case <-b.ended:
	case <-time.After(10 * time.Second):
		t.Fatal("the session did not end")
	}

	var stored model.User
	require.NoError(t, b.db.Take(&stored, user.Id).Error)
	var storedToken model.Token
	require.NoError(t, b.db.Take(&storedToken, token.Id).Error)
	var channel model.Channel
	require.NoError(t, b.db.Take(&channel, 1).Error)
	accounts := realtimeAccounts{wallet: can.wallet - stored.Quota, used: stored.UsedQuota, token: storedToken.UsedQuota, channel: int(channel.UsedQuota - before.UsedQuota)}
	assert.Equal(t, can.tokenQuota-storedToken.RemainQuota, storedToken.UsedQuota)
	if can.subscription > 0 {
		var subscription model.UserSubscription
		require.NoError(t, b.db.Take(&subscription, b.users).Error)
		accounts.subscription = int(subscription.AmountUsed)
	}
	var logs []model.Log
	require.NoError(t, b.db.Where("user_id = ? AND type = ?", user.Id, model.LogTypeConsume).Find(&logs).Error)
	for _, log := range logs {
		accounts.logged = append(accounts.logged, log.Quota)
		assert.Equal(t, modelName, log.ModelName)
		if can.subscription > 0 {
			var paid struct {
				Subscription int `json:"subscription_consumed"`
				Wallet       int `json:"wallet_quota_deducted"`
			}
			require.NoError(t, common.UnmarshalJsonStr(log.Other, &paid))
			assert.Equal(t, [2]int{accounts.subscription, accounts.wallet}, [2]int{paid.Subscription, paid.Wallet}, "who paid, in the log")
		}
	}
	return accounts
}

// A Realtime session costs what its usage log says, however it is priced, paid
// for and ended.
func TestRealtimeSessionIsChargedOnce(t *testing.T) {
	for _, dialect := range []struct{ kind, env string }{{"sqlite", ""}, {"mysql", "TEST_MYSQL_DSN"}, {"postgres", "TEST_POSTGRES_DSN"}} {
		t.Run(dialect.kind, func(t *testing.T) {
			dsn := os.Getenv(dialect.env)
			if dialect.env != "" && dsn == "" {
				t.Skipf("%s not configured", dialect.env)
			}
			billing := newRealtimeBilling(t, dialect.kind, dsn)
			t.Run("each answer is covered", func(t *testing.T) { testRealtimeAnswersAreCovered(t, billing) })
			hello := tokenkit.Count(realtimeByRatio, "Hello")
			for _, price := range []struct {
				model             string
				one, two, stopped int // the last with an unfinished answer
			}{
				{realtimeByRatio, realtimeRatioCost, 2 * realtimeRatioCost, realtimeRatioCost + hello*4*2},
				{realtimeByPrice, realtimePrice, realtimePrice, realtimePrice},
				{realtimeByTokens, realtimeTokenCost, 2 * realtimeTokenCost, realtimeTokenCost + hello*8/2},
			} {
				for _, funding := range []struct {
					name string
					user realtimeUser
				}{
					{"wallet", realtimeUser{wallet: 1_000_000, tokenQuota: 1_000_000}},
					{"trusted wallet", realtimeUser{wallet: 100_000_000}},
					{"subscription", realtimeUser{wallet: 1_000_000, subscription: 1_000_000}},
				} {
					for _, ending := range []struct {
						name         string
						instructions []string
						cost         int
					}{
						{"client leaves", []string{"", ""}, price.two},
						{"client leaves during the answer", []string{"", stopInTheAnswer}, price.stopped},
						{"upstream breaks after the answer", []string{"", breakAfterTheAnswer}, price.two},
						{"upstream breaks before the answer", []string{"", breakBeforeTheAnswer}, price.one},
					} {
						t.Run(price.model+"/"+funding.name+"/"+ending.name, func(t *testing.T) {
							want := realtimeAccounts{token: ending.cost, used: ending.cost, channel: ending.cost, logged: []int{ending.cost}}
							if funding.user.subscription > 0 {
								want.subscription = ending.cost
							} else {
								want.wallet = ending.cost
							}
							assert.Equal(t, want, billing.session(t, price.model, funding.user, ending.instructions...))
						})
					}
				}
			}
		})
	}
}

// Each answer has to be covered before the session goes on, by the wallet, the
// token, or the subscription and what its plan lets the wallet add. An answer
// that is not covered was delivered, so it is charged, and the session ends.
func testRealtimeAnswersAreCovered(t *testing.T, billing *realtimeBilling) {
	const cost = realtimeRatioCost
	for _, tc := range []struct {
		name    string
		user    realtimeUser
		answers int
		want    realtimeAccounts
	}{
		{"wallet", realtimeUser{wallet: 2000}, 2, realtimeAccounts{wallet: 2 * cost, token: 2 * cost}},
		{"token", realtimeUser{wallet: 1_000_000, tokenQuota: 2000}, 2, realtimeAccounts{wallet: 2 * cost, token: 2 * cost}},
		{"subscription without wallet", realtimeUser{subscription: 1_000_000}, 4, realtimeAccounts{subscription: 4 * cost, token: 4 * cost}},
		{"subscription, then wallet", realtimeUser{wallet: 1_000_000, subscription: 2000}, 4, realtimeAccounts{subscription: 2000, wallet: 4*cost - 2000, token: 4 * cost}},
		{"subscription, then a wallet too small", realtimeUser{wallet: 1000, subscription: 2000}, 3, realtimeAccounts{subscription: 2000, wallet: 3*cost - 2000, token: 3 * cost}},
		{"subscription, then wallet, token too small", realtimeUser{wallet: 1_000_000, subscription: 2000, tokenQuota: 2000}, 2, realtimeAccounts{subscription: 2000, wallet: 2*cost - 2000, token: 2 * cost}},
		{"subscription only", realtimeUser{wallet: 1_000_000, subscription: 2000, subscriptionOnly: true}, 2, realtimeAccounts{subscription: 2000, token: 2 * cost}},
		{"free group", realtimeUser{wallet: 1}, 4, realtimeAccounts{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "free group" {
				operation_setting.LoadGroupBillingOption(operation_setting.FreeGroupsOptionKey, `["default"]`)
				t.Cleanup(func() { operation_setting.LoadGroupBillingOption(operation_setting.FreeGroupsOptionKey, `[]`) })
			}
			billing.answers.Store(0)
			total := tc.answers * cost
			tc.want.used, tc.want.channel, tc.want.logged = total, total, []int{total}
			assert.Equal(t, tc.want, billing.session(t, realtimeByRatio, tc.user, "", "", "", ""))
			assert.EqualValues(t, tc.answers, billing.answers.Load())
		})
	}
}
