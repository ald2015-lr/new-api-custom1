package controller

import (
	"context"
	"fmt"
	"maps"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetDeepSeekBalanceUSD(t *testing.T) {
	tests := []struct {
		name            string
		responseJSON    string
		usdExchangeRate float64
		want            float64
		wantErrContains string
	}{
		{
			name:            "prefers USD when USD precedes CNY",
			responseJSON:    `{"balance_infos":[{"currency":"USD","total_balance":"12.50"},{"currency":"CNY","total_balance":"73.00"}]}`,
			usdExchangeRate: 7.3,
			want:            12.5,
		},
		{
			name:            "prefers USD when CNY precedes USD",
			responseJSON:    `{"balance_infos":[{"currency":"CNY","total_balance":"73.00"},{"currency":"USD","total_balance":"12.50"}]}`,
			usdExchangeRate: 7.3,
			want:            12.5,
		},
		{
			name:            "converts CNY when USD is absent",
			responseJSON:    `{"balance_infos":[{"currency":"CNY","total_balance":"73.00"}]}`,
			usdExchangeRate: 7.3,
			want:            10,
		},
		{
			name:            "converts CNY when USD balance is zero",
			responseJSON:    `{"balance_infos":[{"currency":"USD","total_balance":"0.00"},{"currency":"CNY","total_balance":"73.00"}]}`,
			usdExchangeRate: 7.3,
			want:            10,
		},
		{
			name:            "converts CNY when zero USD follows CNY",
			responseJSON:    `{"balance_infos":[{"currency":"CNY","total_balance":"73.00"},{"currency":"USD","total_balance":"0.00"}]}`,
			usdExchangeRate: 7.3,
			want:            10,
		},
		{
			name:            "returns zero when USD balance is zero and CNY is absent",
			responseJSON:    `{"balance_infos":[{"currency":"USD","total_balance":"0.00"}]}`,
			usdExchangeRate: 7.3,
			want:            0,
		},
		{
			name:            "returns error when USD and CNY are absent",
			responseJSON:    `{"balance_infos":[{"currency":"EUR","total_balance":"10.00"}]}`,
			usdExchangeRate: 7.3,
			wantErrContains: "currency USD or CNY not found",
		},
		{
			name:            "returns USD parse error instead of falling back to CNY",
			responseJSON:    `{"balance_infos":[{"currency":"USD","total_balance":"invalid"},{"currency":"CNY","total_balance":"73.00"}]}`,
			usdExchangeRate: 7.3,
			wantErrContains: "invalid syntax",
		},
		{
			name:            "rejects NaN USD balance",
			responseJSON:    `{"balance_infos":[{"currency":"USD","total_balance":"NaN"}]}`,
			usdExchangeRate: 7.3,
			wantErrContains: "USD balance must be finite",
		},
		{
			name:            "rejects negative USD balance",
			responseJSON:    `{"balance_infos":[{"currency":"USD","total_balance":"-1.00"}]}`,
			usdExchangeRate: 7.3,
			wantErrContains: "USD balance must be non-negative",
		},
		{
			name:            "rejects positive infinity CNY balance",
			responseJSON:    `{"balance_infos":[{"currency":"CNY","total_balance":"+Inf"}]}`,
			usdExchangeRate: 7.3,
			wantErrContains: "CNY balance must be finite",
		},
		{
			name:            "rejects negative CNY balance",
			responseJSON:    `{"balance_infos":[{"currency":"CNY","total_balance":"-7.30"}]}`,
			usdExchangeRate: 7.3,
			wantErrContains: "CNY balance must be non-negative",
		},
		{
			name:            "returns error for non-positive CNY exchange rate",
			responseJSON:    `{"balance_infos":[{"currency":"CNY","total_balance":"73.00"}]}`,
			usdExchangeRate: 0,
			wantErrContains: "USD exchange rate must be greater than zero",
		},
		{
			name:            "rejects NaN CNY exchange rate",
			responseJSON:    `{"balance_infos":[{"currency":"CNY","total_balance":"73.00"}]}`,
			usdExchangeRate: math.NaN(),
			wantErrContains: "USD exchange rate must be finite",
		},
		{
			name:            "rejects positive infinity CNY exchange rate",
			responseJSON:    `{"balance_infos":[{"currency":"CNY","total_balance":"73.00"}]}`,
			usdExchangeRate: math.Inf(1),
			wantErrContains: "USD exchange rate must be finite",
		},
		{
			name:            "rejects CNY conversion overflow",
			responseJSON:    `{"balance_infos":[{"currency":"CNY","total_balance":"1.7976931348623157e+308"}]}`,
			usdExchangeRate: math.SmallestNonzeroFloat64,
			wantErrContains: "converted USD balance must be finite",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var response DeepSeekUsageResponse
			require.NoError(t, common.Unmarshal([]byte(test.responseJSON), &response))

			balance, err := getDeepSeekBalanceUSD(response, test.usdExchangeRate)
			if test.wantErrContains != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), test.wantErrContains)
				return
			}

			require.NoError(t, err)
			assert.InDelta(t, test.want, balance, 1e-12)
		})
	}
}

func TestUpdateChannelNewAPIBalanceUsesTheSmallerRemainingQuota(t *testing.T) {
	for _, tc := range []struct {
		name    string
		usage   string
		want    float64
		wantErr string
	}{
		{name: "user quota below the key quota", usage: `{"code":true,"data":{"total_available":2000000,"unlimited_quota":false,"user_quota":{"total_available":500000}}}`, want: 0.5},
		{name: "key quota below the user quota", usage: `{"code":true,"data":{"total_available":500000,"unlimited_quota":false,"user_quota":{"total_available":2000000}}}`, want: 0.5},
		{name: "unlimited key uses the user quota", usage: `{"code":true,"data":{"total_available":0,"unlimited_quota":true,"user_quota":{"total_available":3000000}}}`, want: 3},
		{name: "key quota alone without user quota", usage: `{"code":true,"data":{"total_available":1500000,"unlimited_quota":false}}`, want: 1.5},
		{name: "unlimited key without user quota", usage: `{"code":true,"data":{"total_available":0,"unlimited_quota":true}}`, wantErr: "Allow querying user quota"},
		{name: "upstream rejects the key", usage: `{"success":false,"message":"invalid token"}`, wantErr: "invalid token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupSub2APIBalanceTest(t)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/usage/token/":
					assert.Equal(t, "Bearer sk-upstream", r.Header.Get("Authorization"))
					_, _ = w.Write([]byte(tc.usage))
				case "/api/status":
					assert.Empty(t, r.Header.Get("Authorization"), "the key is not sent to the public status endpoint")
					_, _ = w.Write([]byte(`{"success":true,"data":{"quota_per_unit":1000000}}`))
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			baseURL := server.URL + "/"
			channel := &model.Channel{Type: constant.ChannelTypeNewAPI, BaseURL: &baseURL, Key: "sk-upstream", Name: "new-api-upstream"}
			require.NoError(t, model.DB.Create(channel).Error)

			result, err := updateChannelBalance(channel)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.InDelta(t, tc.want, result.Balance, 1e-9)
			assert.InDelta(t, tc.want, channel.Balance, 1e-9)
		})
	}
}

// An upstream that refuses the balance query must not leave one open
// connection behind per query.
func TestRefusedBalanceQueryReleasesItsConnection(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"invalid key"}`))
	}))
	var open atomic.Int32
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			open.Add(1)
		case http.StateClosed:
			open.Add(-1)
		}
	}
	server.Start()
	defer server.Close()

	client, err := service.GetHttpClientWithProxy("")
	require.NoError(t, err)
	for range 3 {
		_, err := GetResponseBody(http.MethodGet, server.URL, &model.Channel{}, GetAuthHeader("sk-test"))
		require.EqualError(t, err, "status code: 401")
	}
	assert.Eventually(t, func() bool {
		client.CloseIdleConnections()
		return open.Load() == 0
	}, 5*time.Second, 10*time.Millisecond, "only a connection in use is not idle")
}

// A NovelAI balance is the account's Anlas, fixed plus purchased, stored as
// the channel balance; an answer without a valid Anlas balance stores
// nothing. Anlas are not USD, so a NovelAI channel at 0 Anlas is not disabled
// as out of balance: its subscription may still cover generations.
func TestUpdateChannelNovelAIBalanceStoresAnlas(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		want       float64
		wantErr    string
		// wantRead tells a failure that still keeps the account read for
		// the console.
		wantRead bool
	}{
		{name: "fixed and purchased Anlas", status: http.StatusOK, body: `{"tier":3,"active":true,"trainingStepsLeft":{"fixedTrainingStepsLeft":10000,"purchasedTrainingSteps":250}}`, want: 10250},
		{name: "no Anlas", status: http.StatusOK, body: `{"tier":3,"active":true}`, wantErr: "NovelAI account response carries no valid Anlas balance", wantRead: true},
		{name: "rejected key", status: http.StatusUnauthorized, body: `{"statusCode":401,"message":"Invalid accessToken."}`, wantErr: "NovelAI account answered HTTP 401: Invalid accessToken."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupSub2APIBalanceTest(t)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/user/subscription", r.URL.Path)
				assert.Equal(t, "Bearer pst-test", r.Header.Get("Authorization"))
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			channel := &model.Channel{Type: constant.ChannelTypeNovelAI, BaseURL: common.GetPointer(server.URL), Key: "pst-test", Name: "novelai"}
			require.NoError(t, model.DB.Create(channel).Error)

			result, err := updateChannelBalance(channel)

			stored, getErr := model.GetChannelById(channel.Id, true)
			require.NoError(t, getErr)
			reading := stored.GetNovelAIAccount().Keys["0"]
			if tc.wantErr != "" {
				require.EqualError(t, err, tc.wantErr)
				assert.Zero(t, stored.BalanceUpdatedTime)
				if tc.wantRead {
					assert.NotZero(t, reading.ReadAt, "the console still sees the account")
				} else {
					assert.Zero(t, reading.ReadAt)
					assert.Equal(t, tc.wantErr, reading.Error)
				}
				return
			}
			assert.Equal(t, model.NovelAIReadingByBalance, reading.Source)
			require.NoError(t, err)
			assert.Equal(t, tc.want, result.Balance)
			assert.Equal(t, tc.want, stored.Balance)
			assert.NotZero(t, stored.BalanceUpdatedTime)
			// The balance detail names the unit, so the console does not
			// read the Anlas as USD.
			require.NotNil(t, result.Detail)
			require.NotNil(t, result.Detail.Amount)
			assert.Equal(t, tc.want, *result.Detail.Amount)
			assert.Equal(t, "Anlas", result.Detail.Currency)
		})
	}

	t.Run("the owner's account is kept for the console", func(t *testing.T) {
		setupSub2APIBalanceTest(t)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(novelAIOwnerSubscription))
		}))
		defer server.Close()
		channel := &model.Channel{Type: constant.ChannelTypeNovelAI, BaseURL: common.GetPointer(server.URL), Key: "pst-test", Name: "novelai"}
		require.NoError(t, model.DB.Create(channel).Error)

		result, err := updateChannelBalance(channel)

		require.NoError(t, err)
		assert.Equal(t, 19641.0, result.Balance)
		stored, err := model.GetChannelById(channel.Id, true)
		require.NoError(t, err)
		reading := stored.GetNovelAIAccount().Keys["0"]
		assert.Equal(t, int64(model.NovelAIOpusTier), reading.Tier)
		assert.True(t, reading.Active)
		assert.Equal(t, int64(1797945013), reading.ExpiresAt)
		assert.Equal(t, common.GetPointer[int64](0), reading.AnlasFixed)
		assert.Equal(t, common.GetPointer[int64](19641), reading.AnlasPurchased)
		assert.Equal(t, &model.NovelAIUsageReading{Percent: 0, PurchasedPercent: 101, SecondsPerPercent: 7888}, reading.Usage)
		assert.Equal(t, model.NovelAIV5Available, model.NovelAIV5State(&reading))
	})

	t.Run("0 Anlas keeps the channel enabled", func(t *testing.T) {
		setupSub2APIBalanceTest(t)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"tier":3,"active":true,"trainingStepsLeft":{"fixedTrainingStepsLeft":0,"purchasedTrainingSteps":0}}`))
		}))
		defer server.Close()
		channel := &model.Channel{Type: constant.ChannelTypeNovelAI, BaseURL: common.GetPointer(server.URL), Key: "pst-test", Name: "novelai", Status: common.ChannelStatusEnabled, Balance: 5, AutoBan: common.GetPointer(1)}
		require.NoError(t, model.DB.Create(channel).Error)

		_, err := updateAllChannelsBalance(context.Background(), func(int, int) {})
		require.NoError(t, err)

		stored, err := model.GetChannelById(channel.Id, true)
		require.NoError(t, err)
		assert.Zero(t, stored.Balance)
		assert.Equal(t, common.ChannelStatusEnabled, stored.Status)
	})

	// Editing a channel to or from NovelAI clears its balance, which would
	// otherwise be read in the other unit until the next balance query.
	for _, tc := range []struct {
		name                     string
		fromType, toType         int
		balance, wantBalance     float64
		updatedTime, wantUpdated int64
	}{
		{name: "NovelAI to OpenAI", fromType: constant.ChannelTypeNovelAI, toType: constant.ChannelTypeOpenAI, balance: 10250, updatedTime: 1700000000},
		{name: "OpenAI to NovelAI", fromType: constant.ChannelTypeOpenAI, toType: constant.ChannelTypeNovelAI, balance: 500, updatedTime: 1700000000},
		{name: "NovelAI kept", fromType: constant.ChannelTypeNovelAI, toType: constant.ChannelTypeNovelAI, balance: 10250, updatedTime: 1700000000, wantBalance: 10250, wantUpdated: 1700000000},
		{name: "OpenAI to DeepSeek", fromType: constant.ChannelTypeOpenAI, toType: constant.ChannelTypeDeepSeek, balance: 500, updatedTime: 1700000000, wantBalance: 500, wantUpdated: 1700000000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupTaskPluginBindChannelTest(t)
			channel := &model.Channel{Type: tc.fromType, Key: "pst-test", Name: "edited", Status: common.ChannelStatusEnabled, Models: "nai-diffusion-3", Group: "default",
				Balance: tc.balance, BalanceUpdatedTime: tc.updatedTime}
			require.NoError(t, channel.Insert())

			recorder := putUpdateChannel(t, 1, common.RoleRootUser,
				fmt.Sprintf(`{"id":%d,"type":%d,"name":"renamed","models":"nai-diffusion-3","group":"default","balance":0}`, channel.Id, tc.toType))

			require.Contains(t, recorder.Body.String(), `"success":true`)
			stored, err := model.GetChannelById(channel.Id, true)
			require.NoError(t, err)
			assert.Equal(t, tc.toType, stored.Type)
			assert.Equal(t, tc.wantBalance, stored.Balance)
			assert.Equal(t, tc.wantUpdated, stored.BalanceUpdatedTime)
		})
	}
}

// novelAIOwnerSubscription is the owner's NovelAI account as
// /user/subscription answered it: Opus, the subscription's V5 share used up
// and 101% bought.
const novelAIOwnerSubscription = `{"tier":3,"active":true,"paymentProcessor":"chargebee","expiresAt":1797945013,"perks":{"maxPriorityActions":1000,"startPriority":10,"contextTokens":8192,"unlimitedMaxPriority":true,"moduleTrainingSteps":10000},"paymentProcessorData":null,"trainingStepsLeft":{"fixedTrainingStepsLeft":0,"purchasedTrainingSteps":19641},"accountType":0,"isGracePeriod":false,"isPaypal":false,"usage":{"percent":0,"purchasedPercent":101,"isNegative":false,"timeUntilNextPercent":7888},"isNewCustomer":false}`

// novelAIAccountServer plays NovelAI's account API: each key answers its
// entry in answers (an HTTP status for a number below 600), after delay for
// a key in slow. It records the keys read in order and the most reads at
// once.
type novelAIAccountServer struct {
	mu      sync.Mutex
	answers map[string]string
	slow    map[string]time.Duration
	read    []string
	running int
	most    int
}

func (s *novelAIAccountServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	s.mu.Lock()
	s.read = append(s.read, key)
	s.running++
	s.most = max(s.most, s.running)
	answer, delay := s.answers[key], s.slow[key]
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.running--
		s.mu.Unlock()
	}()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
	}
	if status, err := strconv.Atoi(answer); err == nil && status < 600 {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"statusCode":401,"message":"Invalid accessToken."}`))
		return
	}
	_, _ = w.Write([]byte(answer))
}

func (s *novelAIAccountServer) reads() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.read)
}

// novelAIReadingsInfo is the other_info of a NovelAI channel holding
// readings by key index.
func novelAIReadingsInfo(t *testing.T, readings map[string]model.NovelAIKeyReading) string {
	t.Helper()
	encoded, err := common.Marshal(map[string]any{"novelai_account": model.ChannelNovelAIAccount{Keys: readings}})
	require.NoError(t, err)
	return string(encoded)
}

// novelAIReading is an Opus reading at readAt with percent + purchased of
// the V5 allowance left.
func novelAIReading(readAt int64, percent, purchased float64, negative bool, anlas int64) model.NovelAIKeyReading {
	return model.NovelAIKeyReading{ReadAt: readAt, Source: model.NovelAIReadingByRelay, Tier: model.NovelAIOpusTier, Active: true, Anlas: common.GetPointer(anlas),
		Usage: &model.NovelAIUsageReading{Percent: percent, PurchasedPercent: purchased, Negative: negative, SecondsPerPercent: 7888}}
}

// getChannelJSON calls handler as a GET of path with params and returns the
// response, which never carries a key. The test sets gin's mode before: two
// calls at once would race on it.
func getChannelJSON(t *testing.T, handler gin.HandlerFunc, path string, params gin.Params) map[string]any {
	t.Helper()
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Set("id", 1)
	c.Set("role", common.RoleRootUser)
	c.Params = params
	c.Request = httptest.NewRequest(http.MethodGet, path, nil)
	handler(c)
	assert.NotContains(t, recorder.Body.String(), "pst-test")
	var response map[string]any
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response), recorder.Body.String())
	return response
}

// A multi-key NovelAI channel's balance update reads each key, oldest
// reading first and the enabled keys before the disabled ones, two at once,
// and stores every reading in one write: the balance is the Anlas of the
// enabled keys, a key that fails keeps its last reading, and a key not
// started before the deadline is left for the next update. Two updates of a
// channel at once read it once.
func TestNovelAIMultiKeyBalanceReadsEachKey(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupSub2APIBalanceTest(t)
	previousCache := common.MemoryCacheEnabled
	common.MemoryCacheEnabled = false
	savedPlan := novelAIManualPlan
	t.Cleanup(func() {
		common.MemoryCacheEnabled = previousCache
		novelAIManualPlan = savedPlan
	})
	const low = `{"tier":3,"active":true,"trainingStepsLeft":{"fixedTrainingStepsLeft":0,"purchasedTrainingSteps":100},"usage":{"percent":6,"purchasedPercent":0,"isNegative":false,"timeUntilNextPercent":7888}}`
	upstream := &novelAIAccountServer{answers: map[string]string{
		"pst-test-owner": novelAIOwnerSubscription, "pst-test-low": low, "pst-test-bad": "401",
		"pst-test-slow": novelAIOwnerSubscription, "pst-test-off": low,
	}, slow: map[string]time.Duration{"pst-test-slow": 2 * time.Second}}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	newChannel := func(t *testing.T, keys []string, statuses map[int]int, readings map[string]model.NovelAIKeyReading) *model.Channel {
		t.Helper()
		channel := &model.Channel{Type: constant.ChannelTypeNovelAI, BaseURL: common.GetPointer(server.URL), Key: strings.Join(keys, "\n"), Name: t.Name(),
			Status: common.ChannelStatusEnabled, ChannelInfo: model.ChannelInfo{IsMultiKey: true, MultiKeySize: len(keys), MultiKeyStatusList: statuses}}
		if readings != nil {
			channel.OtherInfo = novelAIReadingsInfo(t, readings)
		}
		require.NoError(t, model.DB.Create(channel).Error)
		return channel
	}
	update := func(t *testing.T, id int) map[string]any {
		t.Helper()
		return getChannelJSON(t, UpdateChannelBalance, fmt.Sprintf("/api/channel/update_balance/%d", id), gin.Params{{Key: "id", Value: strconv.Itoa(id)}})
	}

	t.Run("each key is read and the balance is their sum", func(t *testing.T) {
		channel := newChannel(t, []string{"pst-test-owner", "pst-test-low", "pst-test-bad"}, nil, nil)
		response := update(t, channel.Id)
		assert.Equal(t, true, response["success"], response)
		assert.Equal(t, float64(3), response["keys_total"])
		assert.Equal(t, float64(2), response["keys_read"])
		assert.Equal(t, float64(1), response["keys_failed"])
		assert.Equal(t, float64(0), response["keys_skipped"])
		assert.Equal(t, 19741.0, response["balance"])
		detail := response["balance_detail"].(map[string]any)
		assert.Equal(t, "Anlas", detail["currency"])
		assert.NotContains(t, detail, "keys")
		summary := response["novelai_account"].(map[string]any)
		assert.Equal(t, model.NovelAIV5Low, summary["state"])
		assert.Equal(t, float64(1), summary["keys_low"])
		assert.Equal(t, float64(1), summary["keys_read_failed"])
		assert.Equal(t, float64(0), summary["keys_unread"], "a key NovelAI refused was read, and failed")

		stored, err := model.GetChannelById(channel.Id, true)
		require.NoError(t, err)
		assert.Equal(t, 19741.0, stored.Balance)
		readings := stored.GetNovelAIAccount().Keys
		assert.Equal(t, model.NovelAIReadingByBalance, readings["0"].Source)
		assert.Equal(t, "NovelAI account answered HTTP 401: Invalid accessToken.", readings["2"].Error)

		// The detail names the failure as a message the console translates.
		account := getChannelJSON(t, GetNovelAIAccount, "/api/channel/novelai_account", gin.Params{{Key: "id", Value: strconv.Itoa(channel.Id)}})["data"].(map[string]any)
		failed := account["keys"].([]any)[2].(map[string]any)
		assert.Equal(t, model.NovelAIV5ReadFailed, failed["state"])
		assert.Equal(t, "NovelAI account answered HTTP {{status}}: {{message}}", failed["error_key"])
		assert.Equal(t, map[string]any{"status": 401.0, "message": "Invalid accessToken."}, failed["error_params"])
	})

	t.Run("the oldest readings first, enabled keys before disabled ones", func(t *testing.T) {
		novelAIManualPlan.concurrency = 1
		t.Cleanup(func() { novelAIManualPlan = savedPlan })
		now := time.Now().Unix()
		channel := newChannel(t, []string{"pst-test-owner", "pst-test-low", "pst-test-off"}, map[int]int{2: common.ChannelStatusManuallyDisabled},
			map[string]model.NovelAIKeyReading{"0": novelAIReading(now-60, 0, 101, false, 19641), "1": novelAIReading(now-3600, 6, 0, false, 100)})
		before := len(upstream.reads())
		response := update(t, channel.Id)
		assert.Equal(t, true, response["success"], response)
		assert.Equal(t, []string{"pst-test-low", "pst-test-owner", "pst-test-off"}, upstream.reads()[before:])
		assert.Equal(t, 19741.0, response["balance"], "the disabled key is read but not summed")
	})

	t.Run("a key not started before the deadline is left for the next update", func(t *testing.T) {
		novelAIManualPlan.startDeadline, novelAIManualPlan.keyTimeout = 100*time.Millisecond, 300*time.Millisecond
		t.Cleanup(func() { novelAIManualPlan = savedPlan })
		now := time.Now().Unix()
		slowReading := novelAIReading(now-7200, 50, 0, false, 500)
		channel := newChannel(t, []string{"pst-test-owner", "pst-test-slow", "pst-test-low"}, nil, map[string]model.NovelAIKeyReading{
			"0": novelAIReading(now-3600, 0, 101, false, 19641), "1": slowReading, "2": novelAIReading(now-60, 6, 0, false, 100)})
		started := time.Now()
		response := update(t, channel.Id)
		assert.Less(t, time.Since(started), 2*time.Second)
		assert.Equal(t, true, response["success"], response)
		assert.Equal(t, float64(1), response["keys_read"])
		assert.Equal(t, float64(1), response["keys_failed"])
		assert.Equal(t, float64(1), response["keys_skipped"])
		stored, err := model.GetChannelById(channel.Id, true)
		require.NoError(t, err)
		kept := stored.GetNovelAIAccount().Keys["1"]
		assert.Equal(t, slowReading.ReadAt, kept.ReadAt, "the slow key keeps its reading")
		assert.NotEmpty(t, kept.Error)
		assert.NotContains(t, kept.Error, "pst-test")
	})

	t.Run("two updates of a channel at once read it once", func(t *testing.T) {
		upstream.mu.Lock()
		upstream.slow["pst-test-owner"] = 200 * time.Millisecond
		upstream.mu.Unlock()
		t.Cleanup(func() {
			upstream.mu.Lock()
			delete(upstream.slow, "pst-test-owner")
			upstream.mu.Unlock()
		})
		channel := newChannel(t, []string{"pst-test-owner", "pst-test-low"}, nil, nil)
		before := len(upstream.reads())
		var wait sync.WaitGroup
		for range 2 {
			wait.Go(func() {
				response := update(t, channel.Id)
				assert.Equal(t, true, response["success"], response)
			})
		}
		wait.Wait()
		assert.Len(t, upstream.reads()[before:], 2)
	})
}

// An update of all balances, by hand or every CHANNEL_UPDATE_FREQUENCY
// minutes, reads the enabled keys of a NovelAI channel one after another and
// skips a key read in the last few minutes, on any node; with the other
// channels it reads at most four NovelAI accounts at once.
func TestNovelAIBalanceRunReadsEnabledKeys(t *testing.T) {
	setupSub2APIBalanceTest(t)
	savedPlan := novelAIRunPlan
	novelAIRunPlan.pause = 0
	t.Cleanup(func() { novelAIRunPlan = savedPlan })
	upstream := &novelAIAccountServer{answers: map[string]string{}, slow: map[string]time.Duration{}}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	const answer = `{"tier":3,"active":true,"trainingStepsLeft":{"fixedTrainingStepsLeft":0,"purchasedTrainingSteps":100},"usage":{"percent":60,"purchasedPercent":0,"isNegative":false}}`
	for _, key := range []string{"pst-test-run-0", "pst-test-run-1", "pst-test-run-2"} {
		upstream.answers[key] = answer
	}
	multi := &model.Channel{Type: constant.ChannelTypeNovelAI, BaseURL: common.GetPointer(server.URL), Key: "pst-test-run-0\npst-test-run-1\npst-test-run-2", Name: "pool",
		Status: common.ChannelStatusEnabled, ChannelInfo: model.ChannelInfo{IsMultiKey: true, MultiKeySize: 3, MultiKeyStatusList: map[int]int{1: common.ChannelStatusManuallyDisabled}},
		OtherInfo: novelAIReadingsInfo(t, map[string]model.NovelAIKeyReading{"2": novelAIReading(time.Now().Unix()-60, 60, 0, false, 100)})}
	require.NoError(t, model.DB.Create(multi).Error)
	var singles []string
	for i := range 6 {
		key := fmt.Sprintf("pst-test-run-s%d", i)
		singles = append(singles, key)
		upstream.answers[key], upstream.slow[key] = answer, 100*time.Millisecond
		require.NoError(t, model.DB.Create(&model.Channel{Type: constant.ChannelTypeNovelAI, BaseURL: common.GetPointer(server.URL), Key: key, Name: key, Status: common.ChannelStatusEnabled}).Error)
	}

	_, err := updateAllChannelsBalance(context.Background(), func(int, int) {})
	require.NoError(t, err)

	read := upstream.reads()
	assert.Contains(t, read, "pst-test-run-0")
	assert.NotContains(t, read, "pst-test-run-1", "a disabled key")
	assert.NotContains(t, read, "pst-test-run-2", "read a minute ago")
	for _, key := range singles {
		assert.Contains(t, read, key)
	}
	assert.LessOrEqual(t, upstream.most, 4)
	stored, err := model.GetChannelById(multi.Id, true)
	require.NoError(t, err)
	assert.Equal(t, 200.0, stored.Balance)
	assert.Equal(t, model.NovelAIReadingByBalance, stored.GetNovelAIAccount().Keys["0"].Source)
}

// The console finds the NovelAI keys that need attention: the list and the
// search take novelai_v5 (used_up, low, inactive, read_failed or attention),
// keep only the enabled NovelAI channels with such an enabled key and sort them by
// urgency unless asked otherwise; the usage summary counts them the same
// way; a channel's detail lists every key by its number. A list row carries
// the summary instead of the stored readings, which only the server writes
// and which follow their keys.
func TestNovelAIUsageFilterSummaryAndDetail(t *testing.T) {
	gin.SetMode(gin.TestMode)
	initModelListColumnNames(t)
	setupTaskPluginBindChannelTest(t)
	require.NoError(t, model.DB.AutoMigrate(&model.SystemTask{}))
	previousCache := common.MemoryCacheEnabled
	common.MemoryCacheEnabled = false
	t.Cleanup(func() { common.MemoryCacheEnabled = previousCache })
	now := time.Now().Unix()
	lapsed := novelAIReading(now-60, 0, 0, false, 10)
	lapsed.Active, lapsed.Usage = false, nil
	usedUp := novelAIReading(now-60, 0, 0, true, 12)
	usedUp.RecoverAt = now + 3*3600
	refilled := novelAIReading(now-8*3600, 0, 0, true, 50)
	refilled.RecoverAt = now - 3600
	refused := model.NovelAIKeyReading{Error: "NovelAI account answered HTTP 401: Invalid accessToken.", ErrorAt: now - 60}
	type fixture struct {
		name     string
		kind     int
		status   int
		keys     []string
		statuses map[int]int
		readings map[string]model.NovelAIKeyReading
	}
	ids := map[string]int{}
	for _, f := range []fixture{
		{name: "a-used-up", keys: []string{"pst-test-a"}, readings: map[string]model.NovelAIKeyReading{"0": usedUp}},
		{name: "b-pool", keys: []string{"pst-test-b0", "pst-test-b1", "pst-test-b2"}, statuses: map[int]int{2: common.ChannelStatusManuallyDisabled},
			readings: map[string]model.NovelAIKeyReading{"0": novelAIReading(now-60, 6, 0, false, 100), "1": novelAIReading(now-60, 50, 0, false, 200), "2": usedUp}},
		{name: "c-lapsed", keys: []string{"pst-test-c"}, readings: map[string]model.NovelAIKeyReading{"0": lapsed}},
		{name: "d-disabled", status: common.ChannelStatusManuallyDisabled, keys: []string{"pst-test-d"}, readings: map[string]model.NovelAIKeyReading{"0": usedUp}},
		{name: "e-fine", keys: []string{"pst-test-e"}, readings: map[string]model.NovelAIKeyReading{"0": novelAIReading(now-60, 80, 0, false, 900)}},
		{name: "f-openai", kind: constant.ChannelTypeOpenAI, keys: []string{"pst-test-f"}},
		{name: "g-refilled", keys: []string{"pst-test-g"}, readings: map[string]model.NovelAIKeyReading{"0": refilled}},
		{name: "h-refused", keys: []string{"pst-test-h"}, readings: map[string]model.NovelAIKeyReading{"0": refused}},
	} {
		channel := &model.Channel{Type: orDefault(f.kind, constant.ChannelTypeNovelAI), Name: f.name, Key: strings.Join(f.keys, "\n"), Status: orDefault(f.status, common.ChannelStatusEnabled),
			Models: "nai-diffusion-4-5-full", Group: "default", OtherInfo: `{"status_reason":"kept"}`}
		if len(f.keys) > 1 {
			channel.ChannelInfo = model.ChannelInfo{IsMultiKey: true, MultiKeySize: len(f.keys), MultiKeyStatusList: f.statuses}
		}
		if f.readings != nil {
			channel.OtherInfo = novelAIReadingsInfo(t, f.readings)
		}
		require.NoError(t, channel.Insert())
		ids[f.name] = channel.Id
	}
	names := func(response map[string]any) []string {
		t.Helper()
		data := response["data"].(map[string]any)
		var got []string
		for _, item := range data["items"].([]any) {
			row := item.(map[string]any)
			got = append(got, row["name"].(string))
			assert.NotContains(t, row["other_info"], "novelai_account", "the stored readings stay on the server")
			if row["type"] == float64(constant.ChannelTypeNovelAI) {
				assert.Contains(t, row, "novelai_account")
			}
		}
		return got
	}
	list := func(query string) map[string]any {
		return getChannelJSON(t, GetAllChannels, "/api/channel/?"+query, nil)
	}

	for filter, want := range map[string][]string{
		"attention":   {"c-lapsed", "a-used-up", "g-refilled", "b-pool", "h-refused"},
		"used_up":     {"a-used-up"},
		"low":         {"g-refilled", "b-pool"},
		"inactive":    {"c-lapsed"},
		"read_failed": {"h-refused"},
	} {
		response := list("p=1&page_size=20&novelai_v5=" + filter)
		assert.Equal(t, want, names(response), filter)
		assert.Equal(t, float64(len(want)), response["data"].(map[string]any)["total"], filter)
	}
	assert.Equal(t, []string{"a-used-up", "b-pool", "c-lapsed", "g-refilled", "h-refused"}, names(list("p=1&page_size=20&novelai_v5=attention&sort_by=name&sort_order=asc")))
	assert.Equal(t, []string{"c-lapsed", "a-used-up"}, names(list("p=1&page_size=2&novelai_v5=attention")))
	assert.Equal(t, []string{"g-refilled", "b-pool"}, names(list("p=2&page_size=2&novelai_v5=attention")))
	// A page or page size below 1 lists the first page at the default size.
	assert.Equal(t, []string{"h-refused"}, names(list("p=3&page_size=2&novelai_v5=attention")))
	assert.Equal(t, []string{"c-lapsed", "a-used-up", "g-refilled", "b-pool", "h-refused"}, names(list("p=-1&page_size=20&novelai_v5=attention")))
	assert.Equal(t, []string{"c-lapsed", "a-used-up", "g-refilled", "b-pool", "h-refused"}, names(list("p=1&page_size=-5&novelai_v5=attention")))
	assert.Equal(t, []string{"a-used-up"}, names(getChannelJSON(t, SearchChannels, "/api/channel/search?keyword=a-used&novelai_v5=used_up&p=-1&page_size=-5", nil)))
	assert.Empty(t, names(list("p=1&page_size=20&novelai_v5=attention&status=disabled")))
	plain := list("p=1&page_size=20")
	assert.Len(t, names(plain), 8, "without novelai_v5 the list is as before")
	assert.Equal(t, []string{"a-used-up"}, names(getChannelJSON(t, SearchChannels, "/api/channel/search?keyword=a-used&novelai_v5=used_up", nil)))
	assert.Equal(t, []string{"c-lapsed", "a-used-up", "g-refilled", "b-pool", "h-refused"}, names(getChannelJSON(t, SearchChannels, "/api/channel/search?keyword=&novelai_v5=attention", nil)))

	usage := getChannelJSON(t, GetNovelAIUsage, "/api/channel/novelai_usage", nil)["data"].(map[string]any)
	for field, want := range map[string]float64{
		"channels": 6, "keys": 7, "used_up_channels": 1, "used_up_keys": 1, "low_channels": 2, "low_keys": 2,
		"inactive_channels": 1, "inactive_keys": 1, "anlas_low_keys": 2, "recover_at": float64(usedUp.RecoverAt),
		"read_failed_channels": 1, "read_failed_keys": 1, "unread_keys": 0,
	} {
		assert.Equal(t, want, usage[field], field)
	}
	assert.Equal(t, float64(model.NovelAIV5LowPercent), usage["thresholds"].(map[string]any)["low_percent"])

	detail := getChannelJSON(t, GetNovelAIAccount, "/api/channel/novelai_account", gin.Params{{Key: "id", Value: strconv.Itoa(ids["b-pool"])}})["data"].(map[string]any)
	keys := detail["keys"].([]any)
	require.Len(t, keys, 3)
	third := keys[2].(map[string]any)
	assert.Equal(t, float64(2), third["index"])
	assert.Equal(t, false, third["enabled"])
	assert.Equal(t, model.NovelAIV5UsedUp, third["state"])
	assert.Equal(t, model.NovelAIV5Low, detail["state"], "the disabled key does not count")
	openai := getChannelJSON(t, GetNovelAIAccount, "/api/channel/novelai_account", gin.Params{{Key: "id", Value: strconv.Itoa(ids["f-openai"])}})["data"].(map[string]any)
	assert.Empty(t, openai["keys"])

	stored := func(name string) model.ChannelNovelAIAccount {
		t.Helper()
		channel, err := model.GetChannelById(ids[name], true)
		require.NoError(t, err)
		return channel.GetNovelAIAccount()
	}
	// other_info sent with an edit keeps the stored readings.
	recorder := putUpdateChannel(t, 1, common.RoleRootUser, fmt.Sprintf(`{"id":%d,"type":64,"name":"e-fine","models":"nai-diffusion-4-5-full","group":"default","other_info":"{\"novelai_account\":{\"keys\":{}}}"}`, ids["e-fine"]))
	require.Contains(t, recorder.Body.String(), `"success":true`)
	assert.Equal(t, 80.0, stored("e-fine").Keys["0"].Usage.Percent)

	// The readings follow their keys: replaced, appended, deleted.
	recorder = putUpdateChannel(t, 1, common.RoleRootUser, fmt.Sprintf(`{"id":%d,"type":64,"name":"b-pool","models":"nai-diffusion-4-5-full","group":"default","key":"pst-test-new\npst-test-b0"}`, ids["b-pool"]))
	require.Contains(t, recorder.Body.String(), `"success":true`)
	readings := stored("b-pool").Keys
	assert.Equal(t, []string{"1"}, slices.Sorted(maps.Keys(readings)))
	assert.Equal(t, 6.0, readings["1"].Usage.Percent)
	recorder = putUpdateChannel(t, 1, common.RoleRootUser, fmt.Sprintf(`{"id":%d,"type":64,"name":"b-pool","models":"nai-diffusion-4-5-full","group":"default","key":"pst-test-more","key_mode":"append"}`, ids["b-pool"]))
	require.Contains(t, recorder.Body.String(), `"success":true`)
	assert.Equal(t, 6.0, stored("b-pool").Keys["1"].Usage.Percent)
	manage := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(manage)
	c.Set("id", 1)
	c.Set("role", common.RoleRootUser)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/channel/multi_key/manage", strings.NewReader(fmt.Sprintf(`{"channel_id":%d,"action":"delete_key","key_index":0}`, ids["b-pool"])))
	c.Request.Header.Set("Content-Type", "application/json")
	ManageMultiKeys(c)
	require.Contains(t, manage.Body.String(), `"success":true`)
	readings = stored("b-pool").Keys
	assert.Equal(t, []string{"0"}, slices.Sorted(maps.Keys(readings)))
	assert.Equal(t, 6.0, readings["0"].Usage.Percent)
	pool, err := model.GetChannelById(ids["b-pool"], true)
	require.NoError(t, err)
	assert.Equal(t, 100.0, pool.Balance, "the balance follows the keys left")

	// A channel that stops being NovelAI forgets its readings.
	recorder = putUpdateChannel(t, 1, common.RoleRootUser, fmt.Sprintf(`{"id":%d,"type":%d,"name":"a-used-up","models":"gpt-test","group":"default"}`, ids["a-used-up"], constant.ChannelTypeOpenAI))
	require.Contains(t, recorder.Body.String(), `"success":true`)
	assert.Empty(t, stored("a-used-up").Keys)
}

func orDefault(value, fallback int) int {
	if value == 0 {
		return fallback
	}
	return value
}
