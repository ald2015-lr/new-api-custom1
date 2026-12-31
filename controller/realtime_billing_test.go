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
	stopInTheText, refuse, failTheAnswer                       = "stop in the text", "refuse", "fail the answer"
	answerFromTheCache, answerFromAnUnsplitCache               = "answer from the cache", "answer from an unsplit cache"
	answerWithOddCounts                                        = "answer with odd counts"

	// Of the session.update that opens every session.
	realtimeInstructions = "You are a friendly assistant."

	speechModel = "gpt-4o-mini-tts"
)

// realtimeBilling is a gateway with one Realtime channel in front of a fake
// upstream, which answers a response.create with a response.done and, told so by
// its instructions, breaks the connection before or after that, stops in the
// middle, has cached a part of the input, states oddCounts, or has no balance. Its
// speech lasts one second.
type realtimeBilling struct {
	db        *gorm.DB
	answers   atomic.Int32 // of the upstream
	oddCounts atomic.Value // the usage of answerWithOddCounts
	gateway   string
	ended     chan struct{} // one value for each session or request the gateway has settled
	users     int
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
		if r.URL.Path == "/v1/audio/speech" {
			_, _ = w.Write(make([]byte, 24000*2))
			return
		}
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
			instructed := func(instruction string) bool { return strings.Contains(string(message), `"`+instruction+`"`) }
			event := ""
			switch {
			case instructed("session.update"):
				continue
			case instructed(breakBeforeTheAnswer):
				_ = ws.UnderlyingConn().Close()
				return
			case instructed(refuse):
				event = `{"type":"error","error":{"type":"insufficient_quota","code":"insufficient_quota","message":"You exceeded your current quota."}}`
			case instructed(failTheAnswer):
				event = `{"type":"response.done","response":{"status":"failed","status_details":{"type":"failed","error":{"type":"insufficient_quota"}},"usage":null}}`
			}
			if event != "" {
				_ = ws.WriteMessage(websocket.TextMessage, []byte(event))
				return
			}
			if instructed(stopInTheText) {
				_ = ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.text.delta","delta":"Hello"}`))
				continue
			}
			if ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.audio_transcript.delta","delta":"Hello"}`)) != nil {
				return
			}
			if instructed(stopInTheAnswer) {
				continue
			}
			billing.answers.Add(1)
			// As OpenAI reports it: what was cached is a part of the text and the
			// audio, which add up to the input.
			cached := ""
			switch {
			case instructed(answerFromTheCache):
				cached = `,"cached_tokens":40,"cached_tokens_details":{"text_tokens":30,"audio_tokens":10}`
			case instructed(answerFromAnUnsplitCache):
				cached = `,"cached_tokens":110`
			}
			usage := `{"total_tokens":180,"input_tokens":120,"output_tokens":60,"input_token_details":{"text_tokens":100,"audio_tokens":20` + cached + `},"output_token_details":{"text_tokens":50,"audio_tokens":10}}`
			if instructed(answerWithOddCounts) {
				usage = billing.oddCounts.Load().(string)
			}
			if ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.done","response":{"usage":`+usage+`}}`)) != nil {
				return
			}
			if instructed(breakAfterTheAnswer) {
				_ = ws.UnderlyingConn().Close()
				return
			}
		}
	}))
	t.Cleanup(upstream.Close)
	models := strings.Join([]string{realtimeByRatio, realtimeByPrice, realtimeByTokens, speechModel}, ",")
	channel := &model.Channel{Id: 1, Name: "realtime", Key: "test-only", Status: common.ChannelStatusEnabled, Type: constant.ChannelTypeOpenAI, Group: "default", Models: models, BaseURL: &upstream.URL}
	require.NoError(t, billing.db.Create(channel).Error)
	require.NoError(t, channel.AddAbilities(billing.db))

	engine := gin.New()
	engine.GET("/v1/realtime", middleware.TokenAuth(), middleware.Distribute(), func(c *gin.Context) {
		defer func() { billing.ended <- struct{}{} }()
		Relay(c, types.RelayFormatOpenAIRealtime)
	})
	engine.POST("/v1/audio/speech", middleware.TokenAuth(), middleware.Distribute(), func(c *gin.Context) {
		defer func() { billing.ended <- struct{}{} }()
		Relay(c, types.RelayFormatOpenAIAudio)
	})
	server := httptest.NewServer(engine)
	t.Cleanup(server.Close)
	billing.gateway = strings.TrimPrefix(server.URL, "http://")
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

// session runs one session: a session.update, a response.create for each of the
// instructions, waiting for the answer to each, and then a client that leaves,
// unless the gateway has ended the session already.
func (b *realtimeBilling) session(t *testing.T, modelName string, can realtimeUser, instructions ...string) realtimeAccounts {
	t.Helper()
	return b.spend(t, modelName, can, func(key string) {
		client, _, err := websocket.DefaultDialer.Dial("ws://"+b.gateway+"/v1/realtime?model="+modelName, http.Header{"Authorization": {"Bearer " + key}})
		require.NoError(t, err)
		defer client.Close()
		require.NoError(t, client.WriteMessage(websocket.TextMessage, []byte(`{"type":"session.update","session":{"instructions":"`+realtimeInstructions+`"}}`)))
		for _, instruction := range instructions {
			if client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","response":{"instructions":"`+instruction+`"}}`)) != nil {
				break
			}
			for done := false; !done; {
				_, message, err := client.ReadMessage()
				done = err != nil || strings.Contains(string(message), "response.done") || instruction == stopInTheAnswer || instruction == stopInTheText
			}
		}
	})
}

// spend runs use, one session or request, with the API key of a new user and
// returns what that cost.
func (b *realtimeBilling) spend(t *testing.T, modelName string, can realtimeUser, use func(key string)) realtimeAccounts {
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

	use("sk-" + token.Key)
	select {
	case <-b.ended:
	case <-time.After(10 * time.Second):
		t.Fatal("the request did not end")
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
			hello, sent := tokenkit.Count(realtimeByRatio, "Hello"), tokenkit.Count(realtimeByRatio, realtimeInstructions)
			for _, price := range []struct {
				model             string
				one, two, stopped int // the last with an unfinished answer
				unanswered, text  int // sessions with the session.update only, and with text that is not counted
			}{
				{realtimeByRatio, realtimeRatioCost, 2 * realtimeRatioCost, realtimeRatioCost + hello*4*2, sent * 2, sent * 2},
				{realtimeByPrice, realtimePrice, realtimePrice, realtimePrice, 0, realtimePrice},
				{realtimeByTokens, realtimeTokenCost, 2 * realtimeTokenCost, realtimeTokenCost + hello*8/2, sent * 2 / 2, sent * 2 / 2},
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
						{"upstream refuses", []string{refuse}, price.unanswered},
						{"upstream fails the answer", []string{failTheAnswer}, price.unanswered},
						{"client leaves during the text", []string{stopInTheText}, price.text},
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

// An expression prices the audio and the cached input of a session on their own
// when it names them, and at the price of the text when it does not. The running
// charge prices them like the settlement: a wallet that covers one answer and a
// part of the next ends the session after the second one.
func TestRealtimeExpressionPricesAudioAndCache(t *testing.T) {
	billing := newRealtimeBilling(t, "sqlite", "")
	for _, tc := range []struct {
		name, expr string
		answer     string // what each response.create says
		cost       int    // of one answer
		cached     int    // tokens of one answer
	}{
		{"text only", "p * 4 + c * 16", "", (120*4 + 60*16) / 2, 0},
		{"audio", "p * 4 + ai * 32 + c * 16 + ao * 64", "", (100*4 + 20*32 + 50*16 + 10*64) / 2, 0},
		{"audio input", "p * 4 + ai * 32 + c * 16", "", (100*4 + 20*32 + 60*16) / 2, 0},
		{"text only, cached", "p * 4 + c * 16", answerFromTheCache, (120*4 + 60*16) / 2, 40},
		{"audio, cached", "p * 4 + ai * 32 + c * 16 + ao * 64", answerFromTheCache, (100*4 + 20*32 + 50*16 + 10*64) / 2, 40},
		{"cache", "p * 4 + cr * 1 + c * 16", answerFromTheCache, (80*4 + 40 + 60*16) / 2, 40},
		// The 10 cached audio tokens are cached input, not audio input.
		{"cache and audio", "p * 4 + cr * 1 + ai * 32 + c * 16 + ao * 64", answerFromTheCache, (70*4 + 40 + 10*32 + 50*16 + 10*64) / 2, 40},
		// 110 of 120 tokens are cached, so 10 are left for text and audio.
		{"cache and audio, not split", "p * 4 + cr * 1 + ai * 32 + c * 16 + ao * 64", answerFromAnUnsplitCache, (110 + 10*32 + 50*16 + 10*64) / 2, 110},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expr := `tier("base", ` + tc.expr + `)`
			encoded, err := common.Marshal(map[string]string{realtimeByTokens: expr})
			require.NoError(t, err)
			config.UpdateConfigFromMap(config.GlobalConfig.Get("billing_setting"), map[string]string{"billing_expr": string(encoded)})

			billing.answers.Store(0)
			total := 2 * tc.cost
			assert.Equal(t, realtimeAccounts{wallet: total, token: total, used: total, channel: total, logged: []int{total}},
				billing.session(t, realtimeByTokens, realtimeUser{wallet: tc.cost + tc.cost/2, tokenQuota: 1_000_000}, tc.answer, tc.answer, tc.answer, tc.answer))
			assert.EqualValues(t, 2, billing.answers.Load())

			var log model.Log
			require.NoError(t, billing.db.Where("user_id = ? AND type = ?", billing.users, model.LogTypeConsume).Take(&log).Error)
			assert.Equal(t, [2]int{240, 120}, [2]int{log.PromptTokens, log.CompletionTokens})
			var other struct {
				Mode        string `json:"billing_mode"`
				Expr        []byte `json:"expr_b64"`
				Tier        string `json:"matched_tier"`
				TextInput   int    `json:"text_input"`
				AudioInput  int    `json:"audio_input"`
				TextOutput  int    `json:"text_output"`
				AudioOutput int    `json:"audio_output"`
				CacheTokens int    `json:"cache_tokens"`
			}
			require.NoError(t, common.UnmarshalJsonStr(log.Other, &other))
			assert.Equal(t, [3]string{"tiered_expr", expr, "base"}, [3]string{other.Mode, string(other.Expr), other.Tier})
			assert.Equal(t, [5]int{200, 40, 100, 20, 2 * tc.cached}, [5]int{other.TextInput, other.AudioInput, other.TextOutput, other.AudioOutput, other.CacheTokens})
		})
	}
}

// An upstream may state any counts. A part is charged as at most the whole it
// belongs to and nothing as less than 0, so an answer with odd counts neither
// drains the wallet nor takes back what the answers around it cost. The running
// charge agrees: it lets the session go on and is all that is charged.
func TestRealtimeCountsOfTheUpstreamAreBounded(t *testing.T) {
	billing := newRealtimeBilling(t, "sqlite", "")
	const (
		audio  = "p * 4 + ai * 32 + c * 16 + ao * 64"
		cache  = "p * 4 + cr * 1 + c * 16"
		both   = "p * 4 + cr * 1 + ai * 32 + c * 16 + ao * 64"
		counts = `{"total_tokens":%s,"input_tokens":%s,"output_tokens":%s,"input_token_details":{"text_tokens":%s,"audio_tokens":%s,"cached_tokens":%s},"output_token_details":{"text_tokens":%s,"audio_tokens":%s}}`
		huge   = "4000000000000"
	)
	for _, tc := range []struct {
		name, expr string // by ratios without expr
		counts     []any
		cost       int // of the odd answer
	}{
		{"negative audio input", audio, []any{"180", "120", "60", "100", "-100000", "0", "50", "10"}, (120*4 + 50*16 + 10*64) / 2},
		{"negative audio output", audio, []any{"180", "120", "60", "100", "20", "0", "50", "-100000"}, (100*4 + 20*32 + 60*16) / 2},
		{"more audio input than input", audio, []any{"180", "120", "60", "100", huge, "0", "50", "10"}, (120*32 + 50*16 + 10*64) / 2},
		{"more audio output than output", audio, []any{"180", "120", "60", "100", "20", "0", "50", huge}, (100*4 + 20*32 + 60*64) / 2},
		{"audio without a total", audio, []any{"60", "0", "60", "0", huge, "0", "60", "0"}, 60 * 16 / 2},
		{"negative cache", cache, []any{"180", "120", "60", "100", "20", "-100000", "50", "10"}, (120*4 + 60*16) / 2},
		{"more cache than input", cache, []any{"180", "120", "60", "100", "20", huge, "50", "10"}, (120*1 + 60*16) / 2},
		{"negative cache and audio", both, []any{"180", "120", "60", "100", "-100000", "-100000", "50", "-100000"}, (120*4 + 60*16) / 2},
		{"more cached audio than audio", both, []any{"180", "120", "60", "100", "20", `40,"cached_tokens_details":{"audio_tokens":` + huge + `}`, "50", "10"}, (80*4 + 40 + 50*16 + 10*64) / 2},
		{"negative totals", audio, []any{"-300000", "-200000", "-100000", "0", "0", "0", "0", "0"}, 0},
		{"negative totals, text only", "p * 4 + c * 16", []any{"-300000", "-200000", "-100000", "0", "0", "0", "0", "0"}, 0},
		{"negative parts, by ratios", "", []any{"180", "120", "60", "-100000", "-100000", "0", "-100000", "-100000"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			modelName, regular := realtimeByRatio, realtimeRatioCost
			if tc.expr != "" {
				modelName = realtimeByTokens
				encoded, err := common.Marshal(map[string]string{realtimeByTokens: `tier("base", ` + tc.expr + `)`})
				require.NoError(t, err)
				config.UpdateConfigFromMap(config.GlobalConfig.Get("billing_setting"), map[string]string{"billing_expr": string(encoded)})
				regular = billing.session(t, modelName, realtimeUser{wallet: 1_000_000}, "").wallet
			}
			billing.oddCounts.Store(fmt.Sprintf(counts, tc.counts...))
			billing.answers.Store(0)
			total := 2*regular + tc.cost
			assert.Equal(t, realtimeAccounts{wallet: total, token: total, used: total, channel: total, logged: []int{total}},
				billing.session(t, modelName, realtimeUser{wallet: 1_000_000, tokenQuota: 1_000_000}, "", answerWithOddCounts, ""))
			assert.EqualValues(t, 3, billing.answers.Load(), "the session goes on")
		})
	}
}

// Without a price of the owner's own, speech costs the built-in price per token,
// which is OpenAI's $0.015 per minute: not a price per request.
func TestSpeechCostsTheBuiltInPrice(t *testing.T) {
	billing := newRealtimeBilling(t, "sqlite", "")
	ratio_setting.InitRatioSettings()
	spent := billing.spend(t, speechModel, realtimeUser{wallet: 1_000_000}, func(key string) {
		request, err := http.NewRequest(http.MethodPost, "http://"+billing.gateway+"/v1/audio/speech", strings.NewReader(`{"model":"`+speechModel+`","input":"Hi","voice":"alloy","response_format":"pcm"}`))
		require.NoError(t, err)
		request.Header.Set("Authorization", "Bearer "+key)
		request.Header.Set("Content-Type", "application/json")
		response, err := http.DefaultClient.Do(request)
		require.NoError(t, err)
		defer response.Body.Close()
		require.Equal(t, http.StatusOK, response.StatusCode)
	})
	// A second is 17 tokens at $15 per million, "Hi" is one at $0.60.
	const cost = 128
	assert.Equal(t, realtimeAccounts{wallet: cost, token: cost, used: cost, channel: cost, logged: []int{cost}}, spent)
}
