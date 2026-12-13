package novelai

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	appdto "github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
	perfmetrics "github.com/QuantumNous/new-api/pkg/perf_metrics"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"github.com/QuantumNous/new-api/tokenkit"
	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/image/draw"
)

// NovelAI answers the account on its image host (api.novelai.net/user/* now
// answers 400 "update to the image URL"), and a NovelAI-compatible forwarder
// answers it itself, so the account API is at the channel's base URL, which is
// NovelAI's image host when empty.
func TestAccountBaseURLIsTheChannelsImageHost(t *testing.T) {
	for baseURL, want := range map[string]string{
		"":                                      "https://image.novelai.net",
		"  ":                                    "https://image.novelai.net",
		"https://image.novelai.net":             "https://image.novelai.net",
		" https://image.novelai.net/ ":          "https://image.novelai.net",
		"http://IMAGE.NovelAI.net.":             "http://IMAGE.NovelAI.net.",
		"http://10.0.0.2:3585/":                 "http://10.0.0.2:3585",
		"https://nai.example.com/base":          "https://nai.example.com/base",
		"https://image.novelai.net.example.com": "https://image.novelai.net.example.com",
	} {
		assert.Equal(t, want, AccountBaseURL(baseURL), baseURL)
	}
}

// The adaptor sends the native routes to their NovelAI path and a converted
// OpenAI images request to /ai/generate-image; a pass-through body, which
// skips the conversion, and every other route are refused.
func TestAdaptorRequestURLs(t *testing.T) {
	require.NoError(t, i18n.Init())
	adaptor := &Adaptor{}
	for _, tc := range []struct {
		baseURL   string
		relayMode int
		want      string
	}{
		{"", relayconstant.RelayModeNovelAIGenerateImage, "https://image.novelai.net/ai/generate-image"},
		{"https://image.novelai.net/", relayconstant.RelayModeNovelAIGenerateImageStream, "https://image.novelai.net/ai/generate-image-stream"},
		{"http://10.0.0.2:3585", relayconstant.RelayModeNovelAIGenerateImage, "http://10.0.0.2:3585/ai/generate-image"},
	} {
		requestURL, err := adaptor.GetRequestURL(&relaycommon.RelayInfo{RelayMode: tc.relayMode, ChannelMeta: &relaycommon.ChannelMeta{ChannelBaseUrl: tc.baseURL}})
		require.NoError(t, err)
		assert.Equal(t, tc.want, requestURL)
	}

	converted := &Adaptor{generation: &Generation{}}
	streamed := &Adaptor{generation: &Generation{}, streamed: true}
	for _, relayMode := range []int{relayconstant.RelayModeImagesGenerations, relayconstant.RelayModeImagesEdits, relayconstant.RelayModeChatCompletions} {
		info := &relaycommon.RelayInfo{RelayMode: relayMode, ChannelMeta: &relaycommon.ChannelMeta{ChannelBaseUrl: "http://10.0.0.2:3585/", ApiKey: "pst-key"}}
		requestURL, err := converted.GetRequestURL(info)
		require.NoError(t, err)
		assert.Equal(t, "http://10.0.0.2:3585/ai/generate-image", requestURL)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", nil)
		c.Request.Header.Set("Accept", "application/json")
		header := http.Header{}
		require.NoError(t, converted.SetupRequestHeader(c, &header, info))
		assert.Equal(t, "application/json", header.Get("Content-Type"))
		assert.Empty(t, header.Values("Accept"), "NovelAI answers its default zip")
		assert.Equal(t, "Bearer pst-key", header.Get("Authorization"))

		if relayMode == relayconstant.RelayModeChatCompletions {
			// Chat asks NovelAI for the whole answer, whatever its stream.
			continue
		}
		// An images stream on a model that streams asks for NovelAI's events.
		requestURL, err = streamed.GetRequestURL(info)
		require.NoError(t, err)
		assert.Equal(t, "http://10.0.0.2:3585/ai/generate-image-stream", requestURL)
		header = http.Header{}
		require.NoError(t, streamed.SetupRequestHeader(c, &header, info))
		assert.Equal(t, "text/event-stream", header.Get("Accept"))
	}
	stream := (&Generation{Body: map[string]any{"parameters": map[string]any{"steps": 23}}}).RequestBody(true)
	assert.Equal(t, "sse", stream["parameters"].(map[string]any)["stream"])
	_, err := adaptor.ConvertOpenAIRequest(nil, &relaycommon.RelayInfo{RelayMode: relayconstant.RelayModeCompletions}, &dto.GeneralOpenAIRequest{})
	var completionErr *types.NewAPIError
	require.ErrorAs(t, err, &completionErr)
	assert.Equal(t, i18n.Translate("", i18n.MsgNovelAIChannelNativeOnly), completionErr.Error())

	// Pass-through bodies skip the conversions, so the URL refuses too.
	_, err = adaptor.GetRequestURL(&relaycommon.RelayInfo{RelayMode: relayconstant.RelayModeImagesGenerations, ChannelMeta: &relaycommon.ChannelMeta{}})
	var apiErr *types.NewAPIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)
	assert.True(t, types.IsSkipRetryError(apiErr))
	assert.Equal(t, i18n.Translate("", i18n.MsgNovelAIChannelNativeOnly), apiErr.Error())
	_, err = adaptor.ConvertImageRequest(nil, &relaycommon.RelayInfo{}, dto.ImageRequest{Model: "nai-diffusion-4-5-full"})
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)
	assert.Contains(t, adaptor.GetModelList(), "nai-diffusion-4-5-full-inpainting")
	assert.Subset(t, adaptor.GetModelList(), []string{"nai-diffusion-5-full-inpainting", "nai-diffusion-5-full-medium-inpainting"})
	// Every model the channel offers converts, and nothing else.
	assert.ElementsMatch(t, ModelList, slices.Collect(maps.Keys(profiles)))
	// The model square and /v1/models offer an inpainting model only the
	// native endpoint, and every other model the converted ones as well.
	for _, model := range ModelList {
		endpoints := common.GetEndpointTypesByChannelType(constant.ChannelTypeNovelAI, model)
		assert.Equal(t, inpaintingModels[model], slices.Equal([]constant.EndpointType{constant.EndpointTypeNovelAI}, endpoints), model)
	}
}

// The channel test and the balance read the account with GET
// /user/subscription, which spends no Anlas, and nothing else.
func TestFetchSubscriptionReadsTheAccount(t *testing.T) {
	service.InitHttpClient()
	const valid = `{"tier":3,"active":true,"expiresAt":1790000000,"trainingStepsLeft":{"fixedTrainingStepsLeft":10000,"purchasedTrainingSteps":250},"accountType":0}`
	anlas := func(value int64) *int64 { return &value }
	usage := func(timeUntilNextPercent string) string {
		return `{"tier":3,"active":true,"usage":{"percent":42,"purchasedPercent":0,"isNegative":false,"timeUntilNextPercent":` + timeUntilNextPercent + `}}`
	}
	for _, tc := range []struct {
		name, body string
		status     int
		want       *Subscription
		// wantStatus and wantMessage describe a failure.
		wantStatus  int
		wantMessage string
	}{
		{name: "subscription", status: http.StatusOK, body: valid, want: &Subscription{Tier: 3, Active: true, ExpiresAt: 1790000000, Anlas: anlas(10250), AnlasFixed: anlas(10000), AnlasPurchased: anlas(250)}},
		// The owner's account as NovelAI answered it.
		{name: "Opus with purchased usage", status: http.StatusOK, body: ownerSubscription, want: &Subscription{Tier: 3, Active: true, ExpiresAt: 1797945013,
			Anlas: anlas(19641), AnlasFixed: anlas(0), AnlasPurchased: anlas(19641), Usage: &SubscriptionUsage{Percent: 0, PurchasedPercent: 101, RefillPeriod: 7888 * time.Second}}},
		{name: "grace period", status: http.StatusOK, body: `{"tier":3,"active":true,"isGracePeriod":true}`, want: &Subscription{Tier: 3, Active: true, GracePeriod: true}},
		{name: "grace period of another type", status: http.StatusOK, body: `{"tier":3,"active":true,"isGracePeriod":"true"}`, want: &Subscription{Tier: 3, Active: true}},
		// expiresAt counts only as whole seconds: milliseconds, a string or
		// a negative number leave it unknown.
		{name: "expiry in milliseconds", status: http.StatusOK, body: `{"tier":3,"active":true,"expiresAt":1797945013000}`, want: &Subscription{Tier: 3, Active: true}},
		{name: "expiry as a string", status: http.StatusOK, body: `{"tier":3,"active":true,"expiresAt":"1797945013"}`, want: &Subscription{Tier: 3, Active: true}},
		{name: "negative expiry", status: http.StatusOK, body: `{"tier":3,"active":true,"expiresAt":-1}`, want: &Subscription{Tier: 3, Active: true}},
		{name: "fractional expiry", status: http.StatusOK, body: `{"tier":3,"active":true,"expiresAt":1797945013.5}`, want: &Subscription{Tier: 3, Active: true}},
		{name: "inactive account without Anlas fields", status: http.StatusOK, body: `{"tier":0,"active":false}`, want: &Subscription{Tier: 0, Active: false}},
		{name: "purchased steps missing", status: http.StatusOK, body: `{"tier":1,"active":true,"trainingStepsLeft":{"fixedTrainingStepsLeft":5}}`, want: &Subscription{Tier: 1, Active: true}},
		{name: "negative steps", status: http.StatusOK, body: `{"tier":3,"active":true,"trainingStepsLeft":{"fixedTrainingStepsLeft":-1,"purchasedTrainingSteps":0}}`, want: &Subscription{Tier: 3, Active: true}},
		{name: "fractional steps", status: http.StatusOK, body: `{"tier":3,"active":true,"trainingStepsLeft":{"fixedTrainingStepsLeft":1.5,"purchasedTrainingSteps":0}}`, want: &Subscription{Tier: 3, Active: true}},
		{name: "steps past 2^53", status: http.StatusOK, body: `{"tier":3,"active":true,"trainingStepsLeft":{"fixedTrainingStepsLeft":9007199254740991,"purchasedTrainingSteps":1}}`, want: &Subscription{Tier: 3, Active: true}},
		{name: "huge steps", status: http.StatusOK, body: `{"tier":3,"active":true,"trainingStepsLeft":{"fixedTrainingStepsLeft":1e300,"purchasedTrainingSteps":0}}`, want: &Subscription{Tier: 3, Active: true}},
		{name: "steps as a string", status: http.StatusOK, body: `{"tier":3,"active":true,"trainingStepsLeft":{"fixedTrainingStepsLeft":"100","purchasedTrainingSteps":0}}`, want: &Subscription{Tier: 3, Active: true}},
		{name: "steps past float64", status: http.StatusOK, body: `{"tier":3,"active":true,"trainingStepsLeft":{"fixedTrainingStepsLeft":1e400,"purchasedTrainingSteps":0}}`, want: &Subscription{Tier: 3, Active: true}},
		{name: "steps as a boolean", status: http.StatusOK, body: `{"tier":3,"active":true,"trainingStepsLeft":{"fixedTrainingStepsLeft":true,"purchasedTrainingSteps":0}}`, want: &Subscription{Tier: 3, Active: true}},
		{name: "null steps", status: http.StatusOK, body: `{"tier":3,"active":true,"trainingStepsLeft":{"fixedTrainingStepsLeft":null,"purchasedTrainingSteps":0}}`, want: &Subscription{Tier: 3, Active: true}},
		{name: "training steps as an array", status: http.StatusOK, body: `{"tier":3,"active":true,"trainingStepsLeft":[]}`, want: &Subscription{Tier: 3, Active: true}},
		{name: "training steps as a string", status: http.StatusOK, body: `{"tier":3,"active":true,"trainingStepsLeft":"x"}`, want: &Subscription{Tier: 3, Active: true}},
		{name: "largest exact balance", status: http.StatusOK, body: `{"tier":3,"active":true,"trainingStepsLeft":{"fixedTrainingStepsLeft":9007199254740990,"purchasedTrainingSteps":1}}`, want: &Subscription{Tier: 3, Active: true, Anlas: anlas(1<<53 - 1), AnlasFixed: anlas(1<<53 - 2), AnlasPurchased: anlas(1)}},
		// timeUntilNextPercent is the seconds the bar takes to refill one
		// percent; 0 (no refill), a value past 30 days or of another type
		// leaves it unknown, and the usage readable.
		{name: "refill period", status: http.StatusOK, body: usage(`864`), want: &Subscription{Tier: 3, Active: true, Usage: &SubscriptionUsage{Percent: 42, RefillPeriod: 864 * time.Second}}},
		{name: "no refill", status: http.StatusOK, body: usage(`0`), want: &Subscription{Tier: 3, Active: true, Usage: &SubscriptionUsage{Percent: 42}}},
		{name: "negative refill period", status: http.StatusOK, body: usage(`-5`), want: &Subscription{Tier: 3, Active: true, Usage: &SubscriptionUsage{Percent: 42}}},
		{name: "refill period as a string", status: http.StatusOK, body: usage(`"864"`), want: &Subscription{Tier: 3, Active: true, Usage: &SubscriptionUsage{Percent: 42}}},
		{name: "refill period past 30 days", status: http.StatusOK, body: usage(`3e6`), want: &Subscription{Tier: 3, Active: true, Usage: &SubscriptionUsage{Percent: 42}}},
		{name: "no refill period", status: http.StatusOK, body: `{"tier":3,"active":true,"usage":{"percent":42,"purchasedPercent":0,"isNegative":false}}`, want: &Subscription{Tier: 3, Active: true, Usage: &SubscriptionUsage{Percent: 42}}},
		{name: "tier missing", status: http.StatusOK, body: `{"active":true}`, wantStatus: http.StatusInternalServerError, wantMessage: "NovelAI account response is not a subscription"},
		{name: "active missing", status: http.StatusOK, body: `{"tier":3}`, wantStatus: http.StatusInternalServerError, wantMessage: "NovelAI account response is not a subscription"},
		{name: "tier of another type", status: http.StatusOK, body: `{"tier":"3","active":true}`, wantStatus: http.StatusInternalServerError, wantMessage: "NovelAI account response is not a subscription"},
		{name: "not JSON", status: http.StatusOK, body: `<html>`, wantStatus: http.StatusInternalServerError, wantMessage: "NovelAI account response is not a subscription"},
		{name: "oversized", status: http.StatusOK, body: `{"tier":3,"active":true,"padding":"` + strings.Repeat("x", subscriptionResponseLimit) + `"}`, wantStatus: http.StatusInternalServerError, wantMessage: "NovelAI account response exceeds 262144 bytes"},
		{name: "rejected key", status: http.StatusUnauthorized, body: `{"statusCode":401,"message":"Invalid accessToken."}`, wantStatus: http.StatusUnauthorized, wantMessage: "NovelAI account answered HTTP 401: Invalid accessToken."},
		{name: "failure without a message", status: http.StatusBadGateway, body: `bad gateway`, wantStatus: http.StatusBadGateway, wantMessage: "NovelAI account answered HTTP 502"},
		{name: "long message", status: http.StatusTooManyRequests, body: `{"message":"` + strings.Repeat("y", 400) + `"}`, wantStatus: http.StatusTooManyRequests, wantMessage: "NovelAI account answered HTTP 429: " + strings.Repeat("y", maxErrorMessageRunes) + "…"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method)
				assert.Equal(t, "/user/subscription", r.URL.Path)
				assert.Equal(t, "Bearer pst-test", r.Header.Get("Authorization"))
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			subscription, apiErr := FetchSubscription(context.Background(), server.URL+"/", "pst-test", dto.ChannelSettings{}, nil)

			if tc.wantMessage != "" {
				require.NotNil(t, apiErr)
				assert.Nil(t, subscription)
				assert.Equal(t, tc.wantStatus, apiErr.StatusCode)
				assert.Equal(t, tc.wantMessage, apiErr.Error())
				return
			}
			require.Nil(t, apiErr)
			assert.Equal(t, tc.want, subscription)
		})
	}

	t.Run("redirect is returned, not followed with the key", func(t *testing.T) {
		var redirected atomic.Int32
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			redirected.Add(1)
			_, _ = w.Write([]byte(valid))
		}))
		defer target.Close()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/user/subscription", http.StatusFound)
		}))
		defer server.Close()

		subscription, apiErr := FetchSubscription(context.Background(), server.URL, "pst-test", dto.ChannelSettings{}, nil)

		require.NotNil(t, apiErr)
		assert.Nil(t, subscription)
		assert.Equal(t, http.StatusFound, apiErr.StatusCode)
		assert.Zero(t, redirected.Load())
	})

	t.Run("channel proxy and header overrides apply", func(t *testing.T) {
		var proxied atomic.Int32
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			proxied.Add(1)
			// A forward proxy receives the absolute URL of the account host.
			assert.Equal(t, "http://nai-forwarder.invalid/user/subscription", r.URL.String())
			assert.Equal(t, "Bearer pst-override", r.Header.Get("Authorization"))
			assert.Equal(t, "pst-test", r.Header.Get("X-Upstream-Key"))
			_, _ = w.Write([]byte(valid))
		}))
		defer proxy.Close()

		subscription, apiErr := FetchSubscription(context.Background(), "http://nai-forwarder.invalid", "pst-test", dto.ChannelSettings{Proxy: proxy.URL},
			map[string]any{"Authorization": "Bearer pst-override", "X-Upstream-Key": "{api_key}"})

		require.Nil(t, apiErr)
		assert.Equal(t, anlas(10250), subscription.Anlas)
		assert.Equal(t, int32(1), proxied.Load())
	})

	// An official channel (empty base URL) reads its account on NovelAI's
	// image host, not on the retired api.novelai.net. The proxy refuses the
	// tunnel: *.novelai.net is not reachable from the tests.
	t.Run("official channel reads the account on the image host", func(t *testing.T) {
		var tunnels []string
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tunnels = append(tunnels, r.Method+" "+r.Host)
			w.WriteHeader(http.StatusForbidden)
		}))
		defer proxy.Close()

		_, apiErr := FetchSubscription(context.Background(), "", "pst-test", dto.ChannelSettings{Proxy: proxy.URL}, nil)

		require.NotNil(t, apiErr)
		assert.Equal(t, []string{"CONNECT image.novelai.net:443"}, tunnels)
	})
}

// ownerSubscription is the owner's NovelAI account as /user/subscription
// answered it: Opus, the subscription's V5 share used up and 101% bought.
const ownerSubscription = `{"tier":3,"active":true,"paymentProcessor":"chargebee","expiresAt":1797945013,"perks":{"maxPriorityActions":1000,"startPriority":10,"contextTokens":8192,"unlimitedMaxPriority":true,"moduleTrainingSteps":10000},"paymentProcessorData":null,"trainingStepsLeft":{"fixedTrainingStepsLeft":0,"purchasedTrainingSteps":19641},"accountType":0,"isGracePeriod":false,"isPaypal":false,"usage":{"percent":0,"purchasedPercent":101,"isNegative":false,"timeUntilNextPercent":7888},"isNewCustomer":false}`

// TestMain keeps the readings the relay hands to the console away from a
// database these tests do not have; TestRelayHandsTheKeysReadingToTheConsole
// catches them.
func TestMain(m *testing.M) {
	recordReadings = func(int, []model.NovelAIReadingUpdate) {}
	os.Exit(m.Run())
}

// The console classifies a key by the reading the relay takes: the same rule
// as the relay's V5Available for a used-up allowance, any account that is
// not active as inactive whatever its tier, an active one below Opus as
// none, an Opus read without usage as unknown, and low below 10% left. The
// reading keeps the figures NovelAI answered, the expected refill time, and
// the Anlas split only while it adds up to the Anlas.
func TestAccountReadingForTheConsole(t *testing.T) {
	at := time.Unix(1797900000, 0)
	anlas := func(value int64) *int64 { return &value }
	opus := func(percent, purchased float64, negative bool) *Subscription {
		return &Subscription{Tier: opusTier, Active: true, Usage: &SubscriptionUsage{Percent: percent, PurchasedPercent: purchased, Negative: negative, RefillPeriod: 7888 * time.Second}}
	}
	owner := opus(0, 101, false)
	owner.Anlas, owner.AnlasFixed, owner.AnlasPurchased, owner.ExpiresAt = anlas(19641), anlas(0), anlas(19641), 1797945013
	for _, tc := range []struct {
		name    string
		account *Subscription
		want    string
	}{
		{"not read", nil, model.NovelAIV5Unread},
		{"Scroll", &Subscription{Tier: 2, Active: true}, model.NovelAIV5None},
		{"Opus not active", &Subscription{Tier: opusTier, Active: false}, model.NovelAIV5Inactive},
		{"Paper not active", &Subscription{Tier: 0, Active: false}, model.NovelAIV5Inactive},
		{"Opus without usage", &Subscription{Tier: opusTier, Active: true}, model.NovelAIV5Unknown},
		{"counted as used up", opus(40, 0, true), model.NovelAIV5UsedUp},
		{"1.99% left", opus(1.99, 0, false), model.NovelAIV5UsedUp},
		{"2% left", opus(1, 1, false), model.NovelAIV5Low},
		{"9.99% left", opus(9.99, 0, false), model.NovelAIV5Low},
		{"10% left", opus(10, 0, false), model.NovelAIV5Available},
		{"the owner's account", owner, model.NovelAIV5Available},
		{"a negative bar and 3% bought", opus(-1, 3, false), model.NovelAIV5Low},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reading *model.NovelAIKeyReading
			if tc.account != nil {
				read := AccountReading(tc.account, at, model.NovelAIReadingByBalance)
				reading = &read
			}
			state := model.NovelAIV5State(reading)
			assert.Equal(t, tc.want, state)
			if tc.account != nil && tc.account.Opus() {
				assert.Equal(t, !tc.account.V5Available(), state == model.NovelAIV5UsedUp || state == model.NovelAIV5Unknown, "the relay's rule")
			}
		})
	}

	reading := AccountReading(owner, at, model.NovelAIReadingByRelay)
	assert.Equal(t, model.NovelAIKeyReading{ReadAt: at.Unix(), Source: model.NovelAIReadingByRelay, Tier: 3, Active: true, ExpiresAt: 1797945013,
		Anlas: anlas(19641), AnlasFixed: anlas(0), AnlasPurchased: anlas(19641),
		Usage: &model.NovelAIUsageReading{Percent: 0, PurchasedPercent: 101, SecondsPerPercent: 7888}}, reading)

	usedUp := opus(0, 0, true)
	wait, ok := usedUp.V5Recovery()
	require.True(t, ok)
	assert.Equal(t, at.Add(wait).Unix(), AccountReading(usedUp, at, model.NovelAIReadingByRelay).RecoverAt)
	assert.Zero(t, AccountReading(opus(40, 0, true), at, model.NovelAIReadingByRelay).RecoverAt, "a contradicting read names no time")

	// A 402 replaced the Anlas: the split no longer adds up and is dropped.
	refused := *owner
	refused.Anlas = anlas(12)
	split := AccountReading(&refused, at, model.NovelAIReadingByRefusal)
	assert.Equal(t, anlas(12), split.Anlas)
	assert.Nil(t, split.AnlasFixed)
	assert.Nil(t, split.AnlasPurchased)

	assert.Equal(t, model.NovelAIAnlasLowBelow, imageAnlas(freePixels, freeSteps, true, false, 1), "one Anlas-priced V5 image at the basic size")
	assert.EqualValues(t, model.NovelAIV5FreeMarginPercent, v5AllowanceMargin)
}

// About how long until an Opus account's V5 images are free again (2% of the
// bar left, not negative) at the refill rate its read shows: unknown while
// they are free, while the bar does not refill, when the read contradicts
// itself (a positive bar NovelAI counts as used up) and past 7 days.
func TestV5Recovery(t *testing.T) {
	opus := func(percent, purchased float64, negative bool, seconds float64) *Subscription {
		return &Subscription{Tier: opusTier, Active: true, Usage: &SubscriptionUsage{
			Percent: percent, PurchasedPercent: purchased, Negative: negative, RefillPeriod: time.Duration(seconds * float64(time.Second)),
		}}
	}
	scroll := opus(0, 0, true, 864)
	scroll.Tier = 2
	for _, tc := range []struct {
		name    string
		account *Subscription
		want    time.Duration
		ok      bool
	}{
		{"used up at 864 s a percent", opus(0, 0, true, 864), 1728 * time.Second, true},
		{"1% left", opus(1, 0, false, 1800), 1800 * time.Second, true},
		{"1% of bought usage left", opus(0, 1, false, 600), 600 * time.Second, true},
		{"a negative bar", opus(-3, 0, true, 1000), 5000 * time.Second, true},
		{"a positive bar counted as used up", opus(40, 0, true, 864), 0, false},
		{"free now", opus(5, 0, false, 864), 0, false},
		{"no refill", opus(0, 0, true, 0), 0, false},
		{"past 7 days", opus(0, 0, true, 400000), 0, false},
		{"not Opus", scroll, 0, false},
		{"no usage", &Subscription{Tier: opusTier, Active: true}, 0, false},
		{"not read", nil, 0, false},
	} {
		wait, ok := tc.account.V5Recovery()
		assert.Equal(t, tc.ok, ok, tc.name)
		assert.Equal(t, tc.want, wait, tc.name)
	}
}

var updateGolden = flag.Bool("update", false, "update the golden NovelAI request bodies in testdata")

// testImage is a PNG of width x height filled by pixel.
func testImage(width, height int, pixel func(x, y int) color.Color) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			img.Set(x, y, pixel(x, y))
		}
	}
	var buffer bytes.Buffer
	_ = png.Encode(&buffer, img)
	return buffer.Bytes()
}

func solid(c color.Color) func(x, y int) color.Color {
	return func(int, int) color.Color { return c }
}

// pngHeader is a PNG that ends after its IHDR chunk (truecolor at bitDepth,
// Adam7 when interlace is 1): its header reads, its pixels do not decode.
func pngHeader(width, height int, bitDepth, interlace byte) []byte {
	chunk := []byte("IHDR")
	chunk = binary.BigEndian.AppendUint32(chunk, uint32(width))
	chunk = binary.BigEndian.AppendUint32(chunk, uint32(height))
	chunk = append(chunk, bitDepth, 2, 0, 0, interlace)
	data := binary.BigEndian.AppendUint32([]byte("\x89PNG\r\n\x1a\n"), uint32(len(chunk)-4))
	data = append(data, chunk...)
	return binary.BigEndian.AppendUint32(data, crc32.ChecksumIEEE(chunk))
}

// jpegHeader is a JPEG that ends at its scan: a frame header (sof is SOF0,
// baseline, or SOF2, progressive) with a component for each sampling factor
// (horizontal << 4 | vertical).
func jpegHeader(width, height int, sof byte, sampling ...byte) []byte {
	data := []byte{0xff, 0xd8, 0xff, sof}
	data = binary.BigEndian.AppendUint16(data, uint16(8+3*len(sampling)))
	data = append(data, 8)
	data = binary.BigEndian.AppendUint16(data, uint16(height))
	data = binary.BigEndian.AppendUint16(data, uint16(width))
	data = append(data, byte(len(sampling)))
	for i, factors := range sampling {
		data = append(data, byte(i+1), factors, 0)
	}
	return append(data, 0xff, 0xda, 0, 2)
}

// losslessWebPHeader is a lossless WebP that ends after its VP8L header.
func losslessWebPHeader(width, height int) []byte {
	chunk := []byte{0x2f}
	chunk = binary.LittleEndian.AppendUint32(chunk, uint32(width-1)|uint32(height-1)<<14)
	chunk = append(chunk, 0)
	data := binary.LittleEndian.AppendUint32([]byte("RIFF"), uint32(4+8+len(chunk)))
	data = append(data, "WEBPVP8L"...)
	data = binary.LittleEndian.AppendUint32(data, 5)
	return append(data, chunk...)
}

// decodedBase64Image decodes a base64 PNG of a NovelAI request.
func decodedBase64Image(t *testing.T, value any) image.Image {
	t.Helper()
	encoded, ok := value.(string)
	require.True(t, ok, "a base64 string")
	data, err := base64.StdEncoding.DecodeString(encoded)
	require.NoError(t, err)
	require.Equal(t, "png", SniffImageFormat(data), "raw base64 PNG without a data: prefix")
	img, err := png.Decode(bytes.NewReader(data))
	require.NoError(t, err)
	return img
}

// requestJSON marshals a generation's body, with its image and mask replaced
// by "PNG WxH" once they decode as PNGs of the canvas size.
func requestJSON(t *testing.T, generation *Generation) []byte {
	t.Helper()
	body, err := common.Marshal(generation.Body)
	require.NoError(t, err)
	var decoded map[string]any
	require.NoError(t, common.Unmarshal(body, &decoded))
	parameters := decoded["parameters"].(map[string]any)
	for _, key := range []string{"image", "mask"} {
		if value, ok := parameters[key]; ok {
			bounds := decodedBase64Image(t, value).Bounds()
			assert.Equal(t, image.Pt(generation.Width, generation.Height), bounds.Size(), key+" matches the canvas")
			parameters[key] = fmt.Sprintf("PNG %dx%d", bounds.Dx(), bounds.Dy())
		}
	}
	normalized, err := common.IndentJson(mustMarshal(t, decoded))
	require.NoError(t, err)
	return append(normalized, '\n')
}

func mustMarshal(t *testing.T, value any) []byte {
	t.Helper()
	data, err := common.Marshal(value)
	require.NoError(t, err)
	return data
}

func raw(value string) json.RawMessage { return json.RawMessage(value) }

// The NovelAI request of every model family for a generation, an img2img
// and an inpainting, as the web client sends them (params_version 4, its
// preset texts, the V4 captions mirroring input and negative_prompt), from
// the same OpenAI-format input: prompt "1girl, cat ears", negative "bad
// hands", seed 1234567890, an auto size, and for the edits a 96x64 source
// (auto size: its aspect at about 1024x1024, 1216x832) with img2img strength
// 0.5, and a mask whose right half is transparent; and prompts with a Text:
// block, character fields and V3 mixing, whose preset tags go where the web
// client puts them. Run with -update to rewrite testdata/requests after a
// deliberate change, and review the diff.
func TestBuildGenerationGoldenRequests(t *testing.T) {
	require.NoError(t, i18n.Init())
	source := testImage(96, 64, func(x, y int) color.Color { return color.NRGBA{R: uint8(x * 2), G: uint8(y * 3), B: 128, A: 255} })
	mask := testImage(96, 64, func(x, y int) color.Color {
		if x >= 48 {
			return color.NRGBA{}
		}
		return color.NRGBA{A: 255}
	})
	extras := map[string]json.RawMessage{"negative_prompt": raw(`"bad hands"`), "seed": raw("1234567890")}
	type variant struct {
		name   string
		intent GenerationIntent
	}
	models := []string{
		"nai-diffusion-3", "nai-diffusion-furry-3", "nai-diffusion-4-curated-preview", "nai-diffusion-4-full",
		"nai-diffusion-4-5-curated", "nai-diffusion-4-5-full", "nai-diffusion-5-full", "nai-diffusion-5-curated", "nai-diffusion-5-full-medium",
	}
	var variants []variant
	for _, model := range models {
		base := GenerationIntent{Model: model, Prompt: "1girl, cat ears", N: 1, Extras: extras}
		img2img := base
		img2img.Image = source
		img2img.Extras = map[string]json.RawMessage{"negative_prompt": raw(`"bad hands"`), "seed": raw("1234567890"), "strength": raw("0.5")}
		infill := base
		infill.Image, infill.Mask = source, mask
		variants = append(variants, variant{model + "-generate", base}, variant{model + "-img2img", img2img}, variant{model + "-infill", infill})
	}
	partial := GenerationIntent{Model: "nai-diffusion-4-5-full", Prompt: "1girl, cat ears", N: 1, Image: source, Mask: mask,
		Extras: map[string]json.RawMessage{"seed": raw("1234567890"), "strength": raw("0.6"), "noise": raw("0.1")}}
	variants = append(variants, variant{"nai-diffusion-4-5-full-infill-strength", partial})
	for name, prompt := range map[string]string{
		// Before the Text: block, which NovelAI draws as literal text.
		"nai-diffusion-4-5-full-text-block": "1girl, holding sign, Text: OPEN",
		"nai-diffusion-5-full-text-block":   "1girl, holding sign, Text: OPEN",
		// In the first character field only.
		"nai-diffusion-4-5-full-character-fields": "girl | boy",
		// Before each mixed prompt's weight.
		"nai-diffusion-3-mixed-prompts": "cat:0.6 | dog:0.4",
	} {
		model, _, _ := strings.Cut(name, "-text-block")
		model, _, _ = strings.Cut(model, "-character-fields")
		model, _, _ = strings.Cut(model, "-mixed-prompts")
		intent := GenerationIntent{Model: model, Prompt: prompt, N: 1, Extras: extras, Transparent: model == "nai-diffusion-5-full"}
		variants = append(variants, variant{name, intent})
	}

	for _, tc := range variants {
		t.Run(tc.name, func(t *testing.T) {
			generation, apiErr := BuildGeneration(nil, tc.intent)
			require.Nil(t, apiErr)
			got := requestJSON(t, generation)
			path := filepath.Join("testdata", "requests", tc.name+".json")
			if *updateGolden {
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
				require.NoError(t, os.WriteFile(path, got, 0o644))
			}
			want, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.JSONEq(t, string(want), string(got))
		})
	}
}

// buildParameters builds a generation and returns its parameters, failing
// the test on a rejection.
func buildParameters(t *testing.T, intent GenerationIntent) (*Generation, map[string]any) {
	t.Helper()
	if intent.N == 0 {
		intent.N = 1
	}
	generation, apiErr := BuildGeneration(nil, intent)
	require.Nil(t, apiErr)
	var parameters map[string]any
	require.NoError(t, common.Unmarshal(mustMarshal(t, generation.Body["parameters"]), &parameters))
	return generation, parameters
}

// buildRejected builds a generation that must be rejected with a final 400
// and returns the message.
func buildRejected(t *testing.T, intent GenerationIntent) string {
	t.Helper()
	if intent.N == 0 {
		intent.N = 1
	}
	generation, apiErr := BuildGeneration(nil, intent)
	require.NotNil(t, apiErr)
	assert.Nil(t, generation)
	assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)
	assert.True(t, types.IsSkipRetryError(apiErr), "another channel would reject it as well")
	return apiErr.Error()
}

// The OpenAI size becomes NovelAI's canvas: auto is 1024x1024 for a
// generation (aspect_ratio's preset canvas, or its ratio at about that
// area) and the source's aspect ratio within 1024x1024's area for an edit,
// other sizes round to multiples of 64 and shrink into 3,145,728 pixels;
// parameters.width / height set it exactly, and so do the top-level width /
// height under them, each side on its own. n is never clamped: billing
// reserved it, so a count past NovelAI's limit for the area (8 up to
// 360,448 px, 6 up to 409,600, else 4) or a different parameters.n_samples
// is rejected.
func TestBuildGenerationSizeAndCount(t *testing.T) {
	require.NoError(t, i18n.Init())
	wide := testImage(300, 100, solid(color.White))
	for _, tc := range []struct {
		name          string
		intent        GenerationIntent
		width, height int
	}{
		{"auto generation", GenerationIntent{Size: "auto"}, 1024, 1024},
		{"empty size", GenerationIntent{}, 1024, 1024},
		{"rounded to 64", GenerationIntent{Size: "1000x1500"}, 1024, 1472},
		{"small side held at 64", GenerationIntent{Size: "10x20"}, 64, 64},
		{"capped area keeps the aspect", GenerationIntent{Size: "4096x4096"}, 1728, 1728},
		{"extreme aspect stays in the area", GenerationIntent{Size: "65536x64"}, 49152, 64},
		{"aspect_ratio extension", GenerationIntent{Size: "auto", Extras: map[string]json.RawMessage{"aspect_ratio": raw(`"2:3"`)}}, 832, 1216},
		{"aspect_ratio preset", GenerationIntent{Extras: map[string]json.RawMessage{"aspect_ratio": raw(`"3:4"`)}}, 896, 1152},
		{"aspect_ratio without a preset", GenerationIntent{Extras: map[string]json.RawMessage{"aspect_ratio": raw(`"1:2"`)}}, 704, 1408},
		{"edit at the source aspect", GenerationIntent{Image: wide}, 1728, 576},
		// A side held at 64 must not leave the other past Opus's free area,
		// let alone past NovelAI's: an auto size is never rejected.
		{"edit at an extreme aspect stays in the free area", GenerationIntent{Image: testImage(1, 400, solid(color.White))}, 64, 16384},
		{"edit past NovelAI's aspect still gets an auto size", GenerationIntent{Image: testImage(2400, 1, solid(color.White))}, 16384, 64},
		{"edit at an explicit size", GenerationIntent{Image: wide, Size: "512x512"}, 512, 512},
		{"parameters set the canvas", GenerationIntent{Size: "1024x1024", Parameters: map[string]json.RawMessage{"width": raw("832"), "height": raw("1216")}}, 832, 1216},
		{"top-level width and height over size", GenerationIntent{Size: "1024x1024", Extras: map[string]json.RawMessage{"width": raw("832"), "height": raw("1216")}}, 832, 1216},
		{"one top-level side", GenerationIntent{Size: "1024x1024", Extras: map[string]json.RawMessage{"height": raw("1216")}}, 1024, 1216},
		{"parameters over the top level", GenerationIntent{Size: "1024x1024", Extras: map[string]json.RawMessage{"width": raw("832"), "height": raw("1216")}, Parameters: map[string]json.RawMessage{"width": raw("1216")}}, 1216, 1216},
		// Other clients' sides are fitted as size is, not refused.
		{"top-level sides rounded to 64", GenerationIntent{Size: "1024x1024", Extras: map[string]json.RawMessage{"width": raw("1000"), "height": raw("1000")}}, 1024, 1024},
		{"one top-level side rounded", GenerationIntent{Size: "1024x1024", Extras: map[string]json.RawMessage{"height": raw("1500.4")}}, 1024, 1472},
		{"top-level sides scaled into the area", GenerationIntent{Size: "512x512", Extras: map[string]json.RawMessage{"width": raw("2048"), "height": raw("2048")}}, 1728, 1728},
		{"top-level sides as strings", GenerationIntent{Extras: map[string]json.RawMessage{"width": raw(`"832"`), "height": raw(`"1216"`)}}, 832, 1216},
		{"a small top-level side held at 64", GenerationIntent{Size: "1024x1024", Extras: map[string]json.RawMessage{"width": raw("8")}}, 64, 1024},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.intent.Model = "nai-diffusion-4-5-full"
			generation, parameters := buildParameters(t, tc.intent)
			assert.Equal(t, float64(tc.width), parameters["width"])
			assert.Equal(t, float64(tc.height), parameters["height"])
			assert.Equal(t, fmt.Sprintf("%dx%d", tc.width, tc.height), generation.Size())
			assert.LessOrEqual(t, tc.width*tc.height, maxPixels)
			if tc.intent.Size == "" {
				assert.LessOrEqual(t, tc.width*tc.height, autoEditPixels, "an auto size is free on Opus")
			}
		})
	}

	for _, tc := range []struct {
		size string
		n    int
		ok   bool
	}{
		{"512x704", 8, true}, {"512x704", 9, false},
		{"640x640", 6, true}, {"640x640", 7, false},
		{"1024x1024", 4, true}, {"1024x1024", 5, false},
		{"1728x1728", 4, true},
	} {
		t.Run(fmt.Sprintf("n %d at %s", tc.n, tc.size), func(t *testing.T) {
			intent := GenerationIntent{Model: "nai-diffusion-4-5-full", Size: tc.size, N: tc.n}
			if !tc.ok {
				assert.Contains(t, buildRejected(t, intent), "n must be at most")
				return
			}
			_, parameters := buildParameters(t, intent)
			assert.Equal(t, float64(tc.n), parameters["n_samples"])
		})
	}

	for name, intent := range map[string]GenerationIntent{
		"n_samples other than n":            {Size: "512x512", N: 2, Parameters: map[string]json.RawMessage{"n_samples": raw("3")}},
		"n past the tier of width":          {Size: "512x512", N: 8, Parameters: map[string]json.RawMessage{"width": raw("1024"), "height": raw("1024")}},
		"width not a multiple of 64":        {Parameters: map[string]json.RawMessage{"width": raw("1000")}},
		"canvas past the area":              {Parameters: map[string]json.RawMessage{"width": raw("2048"), "height": raw("2048")}},
		"top-level width of 0":              {Extras: map[string]json.RawMessage{"width": raw("0")}},
		"top-level width past size's bound": {Extras: map[string]json.RawMessage{"width": raw("100000")}},
		"top-level height not a number":     {Extras: map[string]json.RawMessage{"height": raw(`"tall"`)}},
		"size not WxH":                      {Size: "large"},
		"size side past the bound":          {Size: "100000x64"},
	} {
		t.Run(name, func(t *testing.T) {
			intent.Model = "nai-diffusion-4-5-full"
			buildRejected(t, intent)
		})
	}
	_, parameters := buildParameters(t, GenerationIntent{Model: "nai-diffusion-4-5-full", N: 2, Parameters: map[string]json.RawMessage{"n_samples": raw("2"), "n": raw("7")}})
	assert.Equal(t, float64(2), parameters["n_samples"], "an equal n_samples is accepted")
	assert.NotContains(t, parameters, "n", "new-api's billing parameters.n never reaches NovelAI")
}

// NovelAI keys come from the parameters object (NovelAI wire names, any key)
// over the top-level extension keys over the OpenAI fields over the model's
// defaults. The relay's own keys cannot be set, keys the relay does not
// interpret go to NovelAI as sent, and the model's rules have the last word.
func TestBuildGenerationPassthroughPrecedence(t *testing.T) {
	require.NoError(t, i18n.Init())
	generation, parameters := buildParameters(t, GenerationIntent{
		Model: "nai-diffusion-4-5-full", Prompt: "1girl",
		Extras: map[string]json.RawMessage{"steps": raw("30"), "scale": raw("4"), "sampler": raw(`"k_euler"`), "seed": raw("77")},
		Parameters: map[string]json.RawMessage{
			"steps": raw("28"), "seed": raw("88"), "noise_schedule": raw(`"native"`),
			"reference_strength_multiple": raw("[0.6]"), "add_original_image": raw("false"), "future_flag": raw(`{"a":1}`),
		},
	})
	assert.Equal(t, float64(28), parameters["steps"], "parameters over the top level")
	assert.Equal(t, float64(4), parameters["scale"], "the top level over the default")
	assert.Equal(t, "k_euler", parameters["sampler"])
	assert.Equal(t, float64(88), parameters["seed"])
	assert.Equal(t, int64(88), generation.Seed)
	assert.Equal(t, "karras", parameters["noise_schedule"], "V4.5 has no native schedule")
	assert.Equal(t, []any{0.6}, parameters["reference_strength_multiple"], "unknown keys are forwarded verbatim")
	assert.Equal(t, false, parameters["add_original_image"], "a forwarded key replaces the relay's default")
	assert.Equal(t, map[string]any{"a": float64(1)}, parameters["future_flag"])

	_, parameters = buildParameters(t, GenerationIntent{Model: "nai-diffusion-4-5-full"})
	assert.Equal(t, float64(28), parameters["steps"], "28 steps by default, Opus's free limit")
	for _, steps := range []string{"1", "23", "50"} {
		_, parameters = buildParameters(t, GenerationIntent{Model: "nai-diffusion-4-5-full", Extras: map[string]json.RawMessage{"steps": raw(steps)}})
		assert.Equal(t, steps, string(mustMarshal(t, parameters["steps"])), "requested steps are sent as asked")
	}

	for _, unset := range []string{"0", "-1", "null"} {
		generation, parameters := buildParameters(t, GenerationIntent{Model: "nai-diffusion-4-5-full", Extras: map[string]json.RawMessage{"seed": raw(unset)}})
		assert.True(t, generation.Seed >= 1 && generation.Seed <= MaxSeed, "seed %s draws one NovelAI takes: %d", unset, generation.Seed)
		assert.Equal(t, float64(generation.Seed), parameters["seed"])
	}

	_, parameters = buildParameters(t, GenerationIntent{Model: "nai-diffusion-5-full", Parameters: map[string]json.RawMessage{
		"noise_schedule": raw(`"exponential"`), "skip_cfg_above_sigma": raw("19"), "dynamic_thresholding": raw("true"),
	}})
	assert.Equal(t, "karras", parameters["noise_schedule"], "V5 always uses karras")
	assert.NotContains(t, parameters, "skip_cfg_above_sigma", "V5 has no Variety+")
	assert.Equal(t, false, parameters["dynamic_thresholding"], "V5 has no decrisper")

	_, parameters = buildParameters(t, GenerationIntent{Model: "nai-diffusion-5-full-medium", Prompt: "1girl", Extras: map[string]json.RawMessage{
		"steps": raw("28"), "sampler": raw(`"k_dpmpp_2m"`), "cfg_rescale": raw("0.5"), "negative_prompt": raw(`"mine"`), "ucPresetId": raw(`"none"`),
	}})
	assert.Equal(t, float64(14), parameters["steps"], "V5 Full Medium fixes its steps")
	assert.Equal(t, "k_euler_ancestral", parameters["sampler"])
	assert.NotContains(t, parameters, "cfg_rescale")
	assert.Equal(t, "nsfw, "+ucV5Heavy, parameters["negative_prompt"], "V5 Full Medium takes only the heavy UC")

	_, parameters = buildParameters(t, GenerationIntent{Model: "nai-diffusion-3", Extras: map[string]json.RawMessage{"sampler": raw(`"nai_smea_dyn"`)}})
	assert.Equal(t, "k_euler_ancestral", parameters["sampler"])
	assert.Equal(t, true, parameters["sm"])
	assert.Equal(t, true, parameters["sm_dyn"])
	_, parameters = buildParameters(t, GenerationIntent{Model: "nai-diffusion-3", Extras: map[string]json.RawMessage{"sampler": raw(`"ddim"`)}})
	assert.Equal(t, "ddim_v3", parameters["sampler"])
	assert.NotContains(t, parameters, "noise_schedule", "DDIM takes no noise schedule")
	for _, steps := range []string{"3", "9", "27", "36", "37"} {
		_, parameters = buildParameters(t, GenerationIntent{Model: "nai-diffusion-furry-3", Extras: map[string]json.RawMessage{"sampler": raw(`"ddim_v3"`), "steps": raw(steps)}})
		assert.Equal(t, "k_euler_ancestral", parameters["sampler"], "NovelAI's DDIM fails at %s steps", steps)
		assert.Equal(t, "karras", parameters["noise_schedule"])
	}
	_, parameters = buildParameters(t, GenerationIntent{Model: "nai-diffusion-4-5-curated", Extras: map[string]json.RawMessage{"variety": raw("true")}, Size: "1024x1024"})
	assert.InDelta(t, 59.047, parameters["skip_cfg_above_sigma"], 0.001, "Variety+ at 1024x1024 on V4.5")

	for name, intent := range map[string]GenerationIntent{
		"relay-owned image":               {Parameters: map[string]json.RawMessage{"image": raw(`"abc"`)}},
		"relay-owned action":              {Parameters: map[string]json.RawMessage{"action": raw(`"infill"`)}},
		"relay-owned stream":              {Parameters: map[string]json.RawMessage{"stream": raw(`"sse"`)}},
		"cache key":                       {Parameters: map[string]json.RawMessage{"image_cache_secret_key": raw(`"k"`)}},
		"steps out of range":              {Extras: map[string]json.RawMessage{"steps": raw("51")}},
		"scale out of range":              {Parameters: map[string]json.RawMessage{"scale": raw("11")}},
		"seed out of range":               {Extras: map[string]json.RawMessage{"seed": raw("4294967289")}},
		"fractional seed":                 {Extras: map[string]json.RawMessage{"seed": raw("1.5")}},
		"steps as text":                   {Extras: map[string]json.RawMessage{"steps": raw(`"many"`)}},
		"unknown sampler":                 {Extras: map[string]json.RawMessage{"sampler": raw(`"ddim_v3"`)}},
		"SMEA on V4.5":                    {Extras: map[string]json.RawMessage{"sm": raw("true")}},
		"unknown noise schedule":          {Extras: map[string]json.RawMessage{"noise_schedule": raw(`"linear"`)}},
		"V3 sampler alias on V4.5":        {Extras: map[string]json.RawMessage{"sampler": raw(`"nai_smea"`)}},
		"light quality only on V5":        {Extras: map[string]json.RawMessage{"qualityPresetId": raw(`"light"`)}},
		"UC preset index past list":       {Extras: map[string]json.RawMessage{"ucPreset": raw("5")}},
		"characters past six on V4.5":     {Extras: map[string]json.RawMessage{"characterPrompts": raw(`[{"prompt":"a"},{"prompt":"b"},{"prompt":"c"},{"prompt":"d"},{"prompt":"e"},{"prompt":"f"},{"prompt":"g"}]`)}},
		"unknown model":                   {Model: "nai-diffusion-2"},
		"inpainting model without a mask": {Model: "nai-diffusion-4-5-full-inpainting"},
		"transparency before V5":          {Transparent: true},
	} {
		t.Run(name, func(t *testing.T) {
			if intent.Model == "" {
				intent.Model = "nai-diffusion-4-5-full"
			}
			buildRejected(t, intent)
		})
	}
	assert.Contains(t, buildRejected(t, GenerationIntent{Model: "nai-diffusion-3", Extras: map[string]json.RawMessage{"characterPrompts": raw(`[{"prompt":"a"}]`)}}), "at most 0 character")
}

// The extension keys come from an allowlist under NovelAI's names; an alias
// counts only when the NovelAI name is absent or null, the first alias set
// winning, other top-level keys are ignored, and keys whose meaning is
// unknown are rejected. A multipart form gives the same fields, with SDK
// bracket keys for parameters.
func TestParseExtensions(t *testing.T) {
	require.NoError(t, i18n.Init())
	// Go visits a map in random order: the result must not depend on it.
	for range 32 {
		extras, parameters, apiErr := ParseExtensions(nil, map[string]json.RawMessage{
			"negative": raw(`"alias"`), "negative_prompt": raw(`"canonical"`), "characters": raw(`[{"prompt":"a"}]`),
			"uc_preset": raw(`"light"`), "steps": raw("28"), "user": raw(`"u-1"`), "moderation": raw(`"low"`),
			"parameters": raw(`{"scale":6}`),
		})
		require.Nil(t, apiErr)
		require.Equal(t, map[string]json.RawMessage{
			"negative_prompt": raw(`"canonical"`), "characterPrompts": raw(`[{"prompt":"a"}]`), "ucPresetId": raw(`"light"`), "steps": raw("28"),
		}, extras)
		require.Equal(t, map[string]json.RawMessage{"scale": raw("6")}, parameters)
	}

	// Other clients' names for the steps, the scale, the negative prompt and
	// the canvas, in their precedence order.
	for _, tc := range []struct {
		name   string
		fields map[string]json.RawMessage
		want   map[string]json.RawMessage
	}{
		{"diffusers and SD WebUI names",
			map[string]json.RawMessage{"num_inference_steps": raw("28"), "cfg_scale": raw("6"), "negativePrompt": raw(`"bad hands"`), "width": raw("832"), "height": raw("1216")},
			map[string]json.RawMessage{"steps": raw("28"), "scale": raw("6"), "negative_prompt": raw(`"bad hands"`), "width": raw("832"), "height": raw("1216")}},
		{"guidance_scale and uc",
			map[string]json.RawMessage{"guidance_scale": raw("4.5"), "uc": raw(`"lowres"`)},
			map[string]json.RawMessage{"scale": raw("4.5"), "negative_prompt": raw(`"lowres"`)}},
		{"NovelAI's names win over the aliases",
			map[string]json.RawMessage{"steps": raw("23"), "num_inference_steps": raw("40"), "scale": raw("5"), "cfg_scale": raw("6"), "guidance_scale": raw("7"), "negative_prompt": raw(`"mine"`), "negative": raw(`"a"`), "negativePrompt": raw(`"b"`), "uc": raw(`"c"`)},
			map[string]json.RawMessage{"steps": raw("23"), "scale": raw("5"), "negative_prompt": raw(`"mine"`)}},
		{"an earlier alias over a later one",
			map[string]json.RawMessage{"cfg_scale": raw("6"), "guidance_scale": raw("7"), "negative": raw(`"a"`), "negativePrompt": raw(`"b"`), "uc": raw(`"c"`)},
			map[string]json.RawMessage{"scale": raw("6"), "negative_prompt": raw(`"a"`)}},
		{"negativePrompt over uc",
			map[string]json.RawMessage{"negativePrompt": raw(`"b"`), "uc": raw(`"c"`)},
			map[string]json.RawMessage{"negative_prompt": raw(`"b"`)}},
		{"a null counts as absent",
			map[string]json.RawMessage{"negative_prompt": raw("null"), "negative": raw("null"), "negativePrompt": raw(`"b"`), "steps": raw("null"), "num_inference_steps": raw("28"), "seed": raw("null")},
			map[string]json.RawMessage{"negative_prompt": raw(`"b"`), "steps": raw("28"), "seed": raw("null")}},
		// Other clients' ranges are wider than NovelAI's: their numbers are
		// brought into it, a step count to a whole number, rather than
		// refused; a NovelAI name keeps its value, and its range.
		{"an alias's number past NovelAI's range",
			map[string]json.RawMessage{"num_inference_steps": raw("60"), "cfg_scale": raw("12")},
			map[string]json.RawMessage{"steps": raw("50"), "scale": raw("10")}},
		{"an alias's number below NovelAI's range",
			map[string]json.RawMessage{"num_inference_steps": raw("0.4"), "guidance_scale": raw("-2")},
			map[string]json.RawMessage{"steps": raw("1"), "scale": raw("0")}},
		{"a step count rounded, a guidance kept",
			map[string]json.RawMessage{"num_inference_steps": raw("28.6"), "guidance_scale": raw(`"7.5"`)},
			map[string]json.RawMessage{"steps": raw("29"), "scale": raw("7.5")}},
		{"an alias that is no number, and NovelAI's names, as sent",
			map[string]json.RawMessage{"num_inference_steps": raw(`"many"`), "scale": raw("12")},
			map[string]json.RawMessage{"steps": raw(`"many"`), "scale": raw("12")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for range 32 {
				extras, _, apiErr := ParseExtensions(nil, tc.fields)
				require.Nil(t, apiErr)
				require.Equal(t, tc.want, extras)
			}
		})
	}

	for _, key := range []string{"cfg", "SMEA", "DYN", "addition"} {
		_, _, apiErr := ParseExtensions(nil, map[string]json.RawMessage{key: raw("5")})
		require.NotNil(t, apiErr, key)
		assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)
	}
	_, _, apiErr := ParseExtensions(nil, map[string]json.RawMessage{"parameters": raw(`[1]`)})
	require.NotNil(t, apiErr)

	// OpenRouter's image_config.aspect_ratio stands in for aspect_ratio.
	extras, _, apiErr := ParseExtensions(nil, map[string]json.RawMessage{"image_config": raw(`{"aspect_ratio":"16:9","image_size":"2K"}`)})
	require.Nil(t, apiErr)
	assert.Equal(t, map[string]json.RawMessage{"aspect_ratio": raw(`"16:9"`)}, extras)
	extras, _, apiErr = ParseExtensions(nil, map[string]json.RawMessage{"aspect_ratio": raw(`"3:2"`), "image_config": raw(`{"aspect_ratio":"16:9"}`)})
	require.Nil(t, apiErr)
	assert.Equal(t, map[string]json.RawMessage{"aspect_ratio": raw(`"3:2"`)}, extras)

	fields := FormFields(map[string][]string{
		"negative_prompt": {"123"}, "steps": {"28"}, "qualityToggle": {"false"}, "parameters[scale]": {"6"}, "parameters[sampler]": {"k_euler"}, "prompt": {"true"},
		"negativePrompt": {"1"}, "uc": {"2"}, "num_inference_steps": {"30"}, "width": {"832"},
	})
	assert.Equal(t, raw(`"123"`), fields["negative_prompt"], "a string key keeps its text")
	assert.Equal(t, [4]json.RawMessage{raw(`"1"`), raw(`"2"`), raw("30"), raw("832")}, [4]json.RawMessage{fields["negativePrompt"], fields["uc"], fields["num_inference_steps"], fields["width"]}, "a negative prompt's aliases stay text, the others are JSON")
	assert.Equal(t, raw("28"), fields["steps"])
	assert.Equal(t, raw("false"), fields["qualityToggle"])
	assert.Equal(t, raw(`"true"`), fields["prompt"])
	var formParameters map[string]json.RawMessage
	require.NoError(t, common.Unmarshal(fields["parameters"], &formParameters))
	assert.Equal(t, map[string]json.RawMessage{"scale": raw("6"), "sampler": raw(`"k_euler"`)}, formParameters)
}

// An OpenAI images request takes NovelAI's keys from its top level, from
// new-api's extra_fields object, or from an extra_body object, in that order
// (a null falls through), and a NovelAI name in any of them over an alias.
// Edits take one image and one mask: a request with more is rejected before
// any is read, so a list of URLs downloads nothing.
func TestImageGenerationIntent(t *testing.T) {
	require.NoError(t, i18n.Init())
	service.InitHttpClient()
	fetch := system_setting.GetFetchSetting()
	savedFetch := *fetch
	// The test server is on loopback, which the SSRF guard refuses.
	fetch.EnableSSRFProtection = false
	savedDownloadMB := constant.MaxFileDownloadMB
	constant.MaxFileDownloadMB = 64
	t.Cleanup(func() { *fetch, constant.MaxFileDownloadMB = savedFetch, savedDownloadMB })
	var downloads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		downloads.Add(1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(testImage(8, 8, solid(color.White)))
	}))
	t.Cleanup(server.Close)
	intent := func(path, body string) (GenerationIntent, *types.NewAPIError) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		request := &dto.ImageRequest{}
		require.NoError(t, common.UnmarshalBodyReusable(c, request))
		relayMode := relayconstant.RelayModeImagesGenerations
		if path == "/v1/images/edits" {
			relayMode = relayconstant.RelayModeImagesEdits
		}
		intent, _, apiErr := imageGenerationIntent(c, &relaycommon.RelayInfo{RelayMode: relayMode, ChannelMeta: &relaycommon.ChannelMeta{}}, request)
		return intent, apiErr
	}

	got, apiErr := intent("/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"1girl","steps":30,"extra_fields":{"negative_prompt":"bad hands","steps":10,"seed":5}}`)
	require.Nil(t, apiErr)
	assert.Equal(t, map[string]json.RawMessage{"negative_prompt": raw(`"bad hands"`), "seed": raw("5"), "steps": raw("30")}, got.Extras)
	got, apiErr = intent("/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"1girl","seed":null,"guidance_scale":8,`+
		`"extra_fields":{"seed":5,"scale":6},"extra_body":{"seed":9,"scale":7,"num_inference_steps":28,"negativePrompt":"bad hands","width":832,"height":1216}}`)
	require.Nil(t, apiErr)
	assert.Equal(t, map[string]json.RawMessage{
		"seed": raw("5"), "scale": raw("6"), "steps": raw("28"), "negative_prompt": raw(`"bad hands"`), "width": raw("832"), "height": raw("1216"),
	}, got.Extras)

	url := func(i int) string { return fmt.Sprintf(`{"image_url":"%s/image.png?%d"}`, server.URL, i) }
	for _, tc := range []struct{ name, body, message string }{
		{"images", `{"model":"nai-diffusion-4-5-full","prompt":"a cat","images":[` + url(0) + `,` + url(1) + `,` + url(2) + `]}`, "the request carries 3"},
		{"image and images", `{"model":"nai-diffusion-4-5-full","prompt":"a cat","image":` + url(0) + `,"images":[` + url(1) + `]}`, "the request carries 2"},
		{"masks", `{"model":"nai-diffusion-4-5-full","prompt":"a cat","images":[` + url(0) + `],"mask":[` + url(1) + `,` + url(2) + `]}`, "mask"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			downloads.Store(0)

			_, apiErr := intent("/v1/images/edits", tc.body)

			require.NotNil(t, apiErr)
			assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)
			assert.Contains(t, apiErr.Error(), tc.message)
			assert.LessOrEqual(t, downloads.Load(), int32(1), "only a lone image is read, the mask list is not")
			if tc.name != "masks" {
				assert.Zero(t, downloads.Load(), "a request with several images downloads none")
			}
		})
	}
	downloads.Store(0)
	got, apiErr = intent("/v1/images/edits", `{"model":"nai-diffusion-4-5-full","prompt":"a cat","images":[`+url(0)+`]}`)
	require.Nil(t, apiErr)
	assert.Equal(t, int32(1), downloads.Load())
	assert.Equal(t, "png", SniffImageFormat(got.Image))
}

// NovelAI does not expand presets, so the relay does as the web client:
// the quality tags after the prompt (after "transparent background" when
// asked for; before a Text: block and in the first character field only, or
// on V3 before each mixed prompt's weight) and the UC preset in front of the
// negative prompt, with "nsfw, "
// first on non-Curated models unless the prompt mentions nsfw. A request
// turns them off with qualityToggle false, qualityPresetId or ucPresetId
// "none" (V3's none is "lowres" without a negative prompt), a channel can
// make them opt-in, and V4 captions a request sends are used verbatim. Tags
// the client wrote itself where they would go are not added again.
func TestBuildGenerationPresets(t *testing.T) {
	require.NoError(t, i18n.Init())
	prompts := func(intent GenerationIntent) (string, string) {
		generation, parameters := buildParameters(t, intent)
		return generation.Body["input"].(string), parameters["negative_prompt"].(string)
	}
	input, negative := prompts(GenerationIntent{Model: "nai-diffusion-5-full", Prompt: "1girl", Transparent: true, Extras: map[string]json.RawMessage{"negative_prompt": raw(`"bad hands"`)}})
	assert.Equal(t, "1girl, transparent background, "+qualityV5Standard, input)
	assert.Equal(t, "nsfw, "+ucV5Heavy+", bad hands", negative)
	input, negative = prompts(GenerationIntent{Model: "nai-diffusion-5-full", Prompt: "1girl, nsfw", Extras: map[string]json.RawMessage{"qualityPresetId": raw(`"light"`), "ucPresetId": raw(`"light"`)}})
	assert.Equal(t, "1girl, nsfw, "+qualityV5Light, input)
	assert.Equal(t, ucV5Light, negative, "no nsfw tag when the prompt asks for it")
	input, negative = prompts(GenerationIntent{Model: "nai-diffusion-4-5-curated", Prompt: "1girl", Extras: map[string]json.RawMessage{"qualityToggle": raw("false"), "negative_prompt": raw(`"bad hands"`)}})
	assert.Equal(t, "1girl", input)
	assert.Equal(t, ucV45CurHeavy+", bad hands", negative, "Curated models get no nsfw tag")
	input, negative = prompts(GenerationIntent{Model: "nai-diffusion-4-full", Prompt: "1girl", Extras: map[string]json.RawMessage{"qualityPresetId": raw(`"none"`), "ucPresetId": raw(`"none"`), "negative_prompt": raw(`"bad hands"`)}})
	assert.Equal(t, "1girl", input)
	assert.Equal(t, "bad hands", negative)
	_, negative = prompts(GenerationIntent{Model: "nai-diffusion-3", Prompt: "1girl", Extras: map[string]json.RawMessage{"ucPresetId": raw(`"none"`)}})
	assert.Equal(t, "lowres", negative)
	_, negative = prompts(GenerationIntent{Model: "nai-diffusion-3", Prompt: "1girl", Extras: map[string]json.RawMessage{"ucPreset": raw("2")}})
	assert.Equal(t, "nsfw, "+ucV3HumanFocus, negative, "the legacy index follows the model's order")

	// The web client's Text: marker: any case, not "text::", at a tag
	// boundary; it ends the base prompt, as does the first single bar. A ||
	// randomizer's bars separate alternatives, not character fields.
	for _, tc := range []struct{ model, prompt, want string }{
		{"nai-diffusion-5-curated", "a shop sign. text: Bakery", "a shop sign, " + qualityV5Standard + ". text: Bakery"},
		{"nai-diffusion-4-5-full", "Text: OPEN", qualityV5Standard + ". Text: OPEN"},
		{"nai-diffusion-4-5-full", "1girl, [Text: hi]", "1girl, " + qualityV5Standard + ". [Text: hi]"},
		{"nai-diffusion-4-5-full", "1girl, ||Text: a|Text: b||", "1girl, " + qualityV5Standard + ". ||Text: a|Text: b||"},
		{"nai-diffusion-4-5-full", "1girl, context: night", "1girl, context: night, " + qualityV5Standard},
		{"nai-diffusion-4-5-full", "1girl, Text::2", "1girl, Text::2, " + qualityV5Standard},
		{"nai-diffusion-4-5-full", "1girl, ||red|blue|| hair | boy", "1girl, ||red|blue|| hair, " + qualityV5Standard + " | boy"},
		{"nai-diffusion-3", "cat:0.2 |frog:-0.5", "cat, " + qualityV3 + ":0.2 |frog, " + qualityV3 + ":-0.5"},
		{"nai-diffusion-3", "cute face :3", "cute face :3, " + qualityV3},
	} {
		input, _ := prompts(GenerationIntent{Model: tc.model, Prompt: tc.prompt})
		assert.Equal(t, tc.want, input, tc.prompt)
	}

	// The quality tags and the transparency tag go in once each: a prompt
	// that holds some of them where they would go, in any order, case,
	// spacing or weight, with full-width commas or line breaks, keeps them
	// as written and gets only the others; inside a longer tag, in a Text:
	// block or in another character field they do not count.
	for _, tc := range []struct {
		name, model, prompt, want string
		extras                    map[string]json.RawMessage
		transparent               bool
	}{
		{name: "at the end", model: "nai-diffusion-4-5-full", prompt: "1girl, very aesthetic, masterpiece, no text", want: "1girl, very aesthetic, masterpiece, no text"},
		{name: "in front", model: "nai-diffusion-5-full", prompt: "very aesthetic, masterpiece, no text, 1girl", want: "very aesthetic, masterpiece, no text, 1girl"},
		{name: "case and spacing", model: "nai-diffusion-4-5-full", prompt: "1girl,Very Aesthetic ,  masterpiece,\nNO TEXT", want: "1girl,Very Aesthetic ,  masterpiece,\nNO TEXT"},
		{name: "full-width commas", model: "nai-diffusion-4-5-full", prompt: "1girl，very aesthetic，masterpiece，no text", want: "1girl，very aesthetic，masterpiece，no text"},
		{name: "a second occurrence", model: "nai-diffusion-4-5-full", prompt: "avery aesthetic, masterpiece, no text, very aesthetic, masterpiece, no text", want: "avery aesthetic, masterpiece, no text, very aesthetic, masterpiece, no text"},
		{name: "inside a word before", model: "nai-diffusion-4-5-full", prompt: "1girl, avery aesthetic, masterpiece, no text", want: "1girl, avery aesthetic, masterpiece, no text, very aesthetic"},
		{name: "inside a word after", model: "nai-diffusion-4-5-full", prompt: "very aesthetic, masterpiece, no texture", want: "very aesthetic, masterpiece, no texture, no text"},
		{name: "inside a longer tag", model: "nai-diffusion-4-5-full", prompt: "1girl, not very aesthetic, masterpiece art, no text bubbles", want: "1girl, not very aesthetic, masterpiece art, no text bubbles, " + qualityV5Standard},
		{name: "some of the tags in another order", model: "nai-diffusion-4-5-full", prompt: "1girl, masterpiece, very aesthetic", want: "1girl, masterpiece, very aesthetic, no text"},
		{name: "another client's quality tags", model: "nai-diffusion-4-5-full", prompt: "masterpiece, best quality, very aesthetic, 1girl", want: "masterpiece, best quality, very aesthetic, 1girl, no text"},
		{name: "weighted tags", model: "nai-diffusion-4-5-full", prompt: "1girl, {{masterpiece}}, 1.2::very aesthetic::, [[no text]]", want: "1girl, {{masterpiece}}, 1.2::very aesthetic::, [[no text]]"},
		{name: "another client's weight", model: "nai-diffusion-4-5-full", prompt: "(masterpiece:1.2), 1girl", want: "(masterpiece:1.2), 1girl, very aesthetic, no text"},
		{name: "one tag a line", model: "nai-diffusion-4-5-full", prompt: "1girl\nmasterpiece\r\nvery aesthetic", want: "1girl\nmasterpiece\r\nvery aesthetic, no text"},
		{name: "another preset's tags", model: "nai-diffusion-5-full", prompt: "1girl, " + qualityV5Standard, want: "1girl, " + qualityV5Standard + ", amazing quality", extras: map[string]json.RawMessage{"qualityPresetId": raw(`"light"`)}},
		{name: "Curated's suffix", model: "nai-diffusion-4-5-curated", prompt: "1girl, " + strings.ToUpper(qualityV45Curated), want: "1girl, " + strings.ToUpper(qualityV45Curated)},
		{name: "before a Text: block", model: "nai-diffusion-4-5-full", prompt: "1girl, very aesthetic, masterpiece, no text, Text: OPEN", want: "1girl, very aesthetic, masterpiece, no text, Text: OPEN"},
		{name: "only in the Text: block", model: "nai-diffusion-4-5-full", prompt: "a sign, Text: very aesthetic, masterpiece, no text", want: "a sign, " + qualityV5Standard + ". Text: very aesthetic, masterpiece, no text"},
		{name: "only in a character field", model: "nai-diffusion-4-5-full", prompt: "girl | boy, very aesthetic, masterpiece, no text", want: "girl, " + qualityV5Standard + " | boy, very aesthetic, masterpiece, no text"},
		{name: "in one V3 mixed prompt", model: "nai-diffusion-3", prompt: "cat, " + qualityV3 + ":0.6 | dog:0.4", want: "cat, " + qualityV3 + ":0.6 | dog, " + qualityV3 + ":0.4"},
		{name: "the transparency tag", model: "nai-diffusion-5-full", prompt: "1girl, Transparent Background", want: "1girl, Transparent Background, " + qualityV5Standard, transparent: true},
		{name: "both", model: "nai-diffusion-5-full", prompt: "1girl, " + qualityV5Standard + ", transparent background", want: "1girl, " + qualityV5Standard + ", transparent background", transparent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			generation, _ := buildParameters(t, GenerationIntent{Model: tc.model, Prompt: tc.prompt, Extras: tc.extras, Transparent: tc.transparent})
			assert.Equal(t, tc.want, generation.Body["input"])
			assert.Equal(t, tc.want, generation.Prompt)
		})
	}

	// The UC preset's tags go in once each too, and so does "nsfw, ": a
	// negative prompt that holds some of them keeps them as written behind
	// the others, with "nsfw, " in front unless the prompt or the negative
	// prompt has nsfw. A tag inside a longer one does not count.
	for _, tc := range []struct{ name, model, negative, want string }{
		{"the web client's UC", "nai-diffusion-5-full", "nsfw, " + ucV5Heavy + ", bad hands", "nsfw, " + ucV5Heavy + ", bad hands"},
		{"the preset without nsfw", "nai-diffusion-5-full", "bad hands, " + ucV5Heavy, "nsfw, bad hands, " + ucV5Heavy},
		{"case and spacing", "nai-diffusion-4-5-full", strings.ToUpper(strings.ReplaceAll(ucV5Heavy, ", ", " ,")), "nsfw, " + strings.ToUpper(strings.ReplaceAll(ucV5Heavy, ", ", " ,"))},
		{"nsfw in the negative prompt", "nai-diffusion-5-full", "NSFW, bad hands", ucV5Heavy + ", NSFW, bad hands"},
		{"part of the preset", "nai-diffusion-5-full", "lowres, artistic error", "nsfw, " + strings.TrimPrefix(ucV5Heavy, "lowres, artistic error, ") + ", lowres, artistic error"},
		{"part of the preset in another order", "nai-diffusion-5-full", "worst quality, bad hands, LOWRES", "nsfw, " + strings.NewReplacer("lowres, ", "", "worst quality, ", "").Replace(ucV5Heavy) + ", worst quality, bad hands, LOWRES"},
		{"inside a longer tag", "nai-diffusion-4-full", "artistic error, white blank page", "nsfw, " + strings.Replace(ucV4FullHeavy, "white blank page, ", "", 1) + ", artistic error, white blank page"},
		{"a Curated preset", "nai-diffusion-4-5-curated", ucV45CurHeavy, ucV45CurHeavy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, negative := prompts(GenerationIntent{Model: tc.model, Prompt: "1girl", Extras: map[string]json.RawMessage{"negative_prompt": mustMarshal(t, tc.negative)}})
			assert.Equal(t, tc.want, negative)
		})
	}

	// A channel can make the presets opt-in.
	input, negative = prompts(GenerationIntent{Model: "nai-diffusion-4-5-full", Prompt: "1girl", PresetsOff: true, Extras: map[string]json.RawMessage{"negative_prompt": raw(`"bad hands"`)}})
	assert.Equal(t, "1girl", input)
	assert.Equal(t, "bad hands", negative)
	input, negative = prompts(GenerationIntent{Model: "nai-diffusion-4-5-full", Prompt: "1girl", PresetsOff: true, Extras: map[string]json.RawMessage{"qualityToggle": raw("true"), "ucPresetId": raw(`"light"`)}})
	assert.Equal(t, "1girl, "+qualityV5Standard, input)
	assert.Equal(t, "nsfw, "+ucV45FullLight, negative)

	generation, parameters := buildParameters(t, GenerationIntent{Model: "nai-diffusion-4-5-full", Prompt: "ignored", Parameters: map[string]json.RawMessage{
		"v4_prompt":          raw(`{"caption":{"base_caption":"expert","char_captions":[]},"use_coords":false,"use_order":true}`),
		"v4_negative_prompt": raw(`{"caption":{"base_caption":"expert uc","char_captions":[]},"legacy_uc":false}`),
	}})
	assert.Equal(t, "expert", generation.Body["input"])
	assert.Equal(t, "expert", generation.Prompt)
	assert.Equal(t, "expert uc", parameters["negative_prompt"])
	assert.Equal(t, "expert", parameters["v4_prompt"].(map[string]any)["caption"].(map[string]any)["base_caption"])

	_, parameters = buildParameters(t, GenerationIntent{Model: "nai-diffusion-4-5-full", Prompt: "2girls", Extras: map[string]json.RawMessage{
		"characterPrompts": raw(`[{"prompt":"girl, red hair","uc":"hat","center":{"x":0.25,"y":0.62}},{"prompt":"off","enabled":false},{"prompt":"girl, blue hair"}]`),
	}})
	assert.Equal(t, true, parameters["use_coords"])
	assert.Equal(t, []any{
		map[string]any{"prompt": "girl, red hair", "uc": "hat", "center": map[string]any{"x": 0.3, "y": 0.7}, "enabled": true},
		map[string]any{"prompt": "girl, blue hair", "uc": "", "center": map[string]any{"x": float64(0), "y": float64(0)}, "enabled": true},
	}, parameters["characterPrompts"], "V4.5 snaps a position to its grid, 0,0 is automatic")
	captions := parameters["v4_prompt"].(map[string]any)["caption"].(map[string]any)["char_captions"].([]any)
	assert.Equal(t, map[string]any{"char_caption": "girl, red hair", "centers": []any{map[string]any{"x": 0.3, "y": 0.7}}}, captions[0])
	negatives := parameters["v4_negative_prompt"].(map[string]any)["caption"].(map[string]any)["char_captions"].([]any)
	assert.Equal(t, "hat", negatives[0].(map[string]any)["char_caption"])
}

// An edit's image and mask go to NovelAI at exactly the canvas size: the
// centred part with the canvas's aspect ratio, resampled (the mask with
// nearest neighbour). OpenAI's mask marks the area to edit with transparent
// pixels, NovelAI's with white on black, snapped to its 8x8 latent blocks; a
// mask without transparency is read as a black-and-white NovelAI mask, and
// one that selects nothing is rejected. A V5 Curated edit with a mask
// inpaints with V4.5 Curated's inpainting model and its rules.
func TestBuildGenerationEditImages(t *testing.T) {
	require.NoError(t, i18n.Init())
	// Red | green | blue thirds: a square canvas keeps the green centre.
	thirds := testImage(192, 64, func(x, y int) color.Color {
		switch {
		case x < 64:
			return color.NRGBA{R: 255, A: 255}
		case x < 128:
			return color.NRGBA{G: 255, A: 255}
		}
		return color.NRGBA{B: 255, A: 255}
	})
	generation, parameters := buildParameters(t, GenerationIntent{Model: "nai-diffusion-4-5-full", Image: thirds, Size: "64x64"})
	assert.Equal(t, ActionImg2Img, generation.Action)
	resized := decodedBase64Image(t, parameters["image"])
	assert.Equal(t, image.Rect(0, 0, 64, 64), resized.Bounds())
	for _, point := range []image.Point{{0, 0}, {63, 63}, {32, 32}} {
		r, g, b, _ := resized.At(point.X, point.Y).RGBA()
		assert.Equal(t, [3]uint32{0, 0xffff, 0}, [3]uint32{r, g, b}, "cover crop keeps the centre at %v", point)
	}
	assert.Equal(t, 0.7, parameters["strength"], "web default img2img strength")
	assert.Equal(t, float64(0), parameters["noise"])
	assert.Equal(t, true, parameters["color_correct"])
	assert.Equal(t, parameters["seed"], parameters["extra_noise_seed"])

	maskValue := func(img image.Image, x, y int) uint32 {
		r, g, b, a := img.At(x, y).RGBA()
		require.Equal(t, uint32(0xffff), a, "NovelAI's mask is opaque")
		require.Equal(t, r, g)
		require.Equal(t, r, b)
		return r >> 8
	}
	// OpenAI mask at half the image size: the square crop keeps columns
	// 32-63, transparent up to column 42, which at 128x128 covers columns
	// 0-43: blocks 0-4 white, block 5 (40-47) half white, so black.
	openAIMask := testImage(96, 32, func(x, y int) color.Color {
		if x < 32+11 {
			return color.NRGBA{}
		}
		return color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	})
	source := testImage(192, 64, solid(color.Gray{Y: 128}))
	generation, parameters = buildParameters(t, GenerationIntent{Model: "nai-diffusion-5-curated", Image: source, Mask: openAIMask, Size: "128x128"})
	assert.Equal(t, ActionInfill, generation.Action)
	assert.Equal(t, "nai-diffusion-4-5-curated-inpainting", generation.Model, "V5 Curated inpaints with V4.5 Curated's model")
	assert.Equal(t, "nai-diffusion-4-5-curated-inpainting", generation.Body["model"])
	assert.NotContains(t, parameters, "straight_alpha", "V4.5 Curated's rules")
	assert.Equal(t, float64(5), parameters["scale"])
	assert.Equal(t, "NativeInfillingRequest", parameters["request_type"])
	assert.Equal(t, float64(1), parameters["inpaintImg2ImgStrength"], "pure inpainting")
	assert.NotContains(t, parameters, "img2img")
	mask := decodedBase64Image(t, parameters["mask"])
	assert.Equal(t, image.Rect(0, 0, 128, 128), mask.Bounds())
	assert.Equal(t, uint32(255), maskValue(mask, 0, 0))
	assert.Equal(t, uint32(255), maskValue(mask, 39, 127))
	assert.Equal(t, uint32(0), maskValue(mask, 40, 0), "an 8x8 block half white or less stays black")
	assert.Equal(t, uint32(0), maskValue(mask, 43, 0))
	assert.Equal(t, uint32(0), maskValue(mask, 127, 64))

	// A black-and-white mask without transparency: white repaints.
	bw := testImage(64, 64, func(x, y int) color.Color {
		if y >= 32 {
			return color.White
		}
		return color.Black
	})
	_, parameters = buildParameters(t, GenerationIntent{Model: "nai-diffusion-3", Image: testImage(64, 64, solid(color.White)), Mask: bw, Size: "64x64"})
	mask = decodedBase64Image(t, parameters["mask"])
	assert.Equal(t, uint32(0), maskValue(mask, 10, 10))
	assert.Equal(t, uint32(255), maskValue(mask, 10, 40))
	assert.Equal(t, false, parameters["sm"], "no SMEA with an image")

	// Each canvas pixel reads the mask's pixel nearest its centre: on a
	// 64x64 canvas, a 128x128 mask white in its odd columns is all white.
	oddColumns := testImage(128, 128, func(x, y int) color.Color {
		if x%2 == 1 {
			return color.White
		}
		return color.Black
	})
	_, parameters = buildParameters(t, GenerationIntent{Model: "nai-diffusion-4-5-full", Image: testImage(128, 128, solid(color.White)), Mask: oddColumns, Size: "64x64"})
	mask = decodedBase64Image(t, parameters["mask"])
	assert.Equal(t, uint32(255), maskValue(mask, 0, 0))
	assert.Equal(t, uint32(255), maskValue(mask, 63, 63))

	opaque := testImage(64, 64, solid(color.Black))
	assert.Contains(t, buildRejected(t, GenerationIntent{Model: "nai-diffusion-4-5-full", Image: opaque, Mask: opaque}), "mask selects no area")
	assert.Contains(t, buildRejected(t, GenerationIntent{Model: "nai-diffusion-4-5-full", Image: []byte("GIF89a"), Size: "64x64"}), "must be a PNG, JPEG or WebP")
	buildRejected(t, GenerationIntent{Model: "nai-diffusion-4-5-full", Mask: bw})
	buildRejected(t, GenerationIntent{Model: "nai-diffusion-3", Image: opaque, Mask: bw, Extras: map[string]json.RawMessage{"strength": raw("0.5")}})
	buildRejected(t, GenerationIntent{Model: "nai-diffusion-4-5-full", Image: opaque, Extras: map[string]json.RawMessage{"strength": raw("1")}})

	// Transparency: V5 only, and not on V5 Curated's V4.5 inpainting.
	_, parameters = buildParameters(t, GenerationIntent{Model: "nai-diffusion-5-full", Transparent: true})
	assert.Equal(t, true, parameters["straight_alpha"])
	assert.Equal(t, true, parameters["tag_hint_transparent_background"])
	_, parameters = buildParameters(t, GenerationIntent{Model: "nai-diffusion-5-full"})
	assert.NotContains(t, parameters, "tag_hint_transparent_background")
	buildRejected(t, GenerationIntent{Model: "nai-diffusion-5-curated", Image: source, Mask: openAIMask, Transparent: true})

	// A mask of another size than the image is stretched over it, so both
	// get the same crop: rows 0-47 of a 128x128 mask over a 256x128 image
	// are canvas rows 0-23 at 128x64, not the rows of the mask's own crop.
	topRows := testImage(128, 128, func(x, y int) color.Color {
		if y < 48 {
			return color.NRGBA{}
		}
		return color.NRGBA{A: 255}
	})
	_, parameters = buildParameters(t, GenerationIntent{Model: "nai-diffusion-4-5-full", Image: testImage(256, 128, solid(color.White)), Mask: topRows, Size: "128x64"})
	mask = decodedBase64Image(t, parameters["mask"])
	for y := range 64 {
		want := uint32(0)
		if y < 24 {
			want = 255
		}
		assert.Equal(t, want, maskValue(mask, 0, y), "canvas row %d", y)
	}
}

// Image work is bounded by memory, not pixels, and comes last. An image may
// take at most 64 MiB to decode, read from its header: a 16-bit PNG decodes
// at 8 bytes a pixel, an interlaced one at twice its pixels, a progressive
// JPEG keeps 4-byte coefficients for each sample, a lossless WebP a copy of
// its pixels; and it has at most 65535 pixels a side. Headers are checked
// before anything decodes, and the source decodes only once everything else
// is valid, after the mask, so a mask that selects nothing (a free 400)
// costs no source decode. The work of all requests shares imageWork: a
// request reserves the memory its work holds (to the byte), waits while
// other requests hold it, and ends when its client leaves. The resize holds
// about its canvas and the crop's rows, not a buffer of 32 bytes for each
// canvas column and crop row, and a mask's pixels are read without an
// allocation each.
func TestBuildGenerationBoundsImageWork(t *testing.T) {
	require.NoError(t, i18n.Init())
	area := testImage(64, 64, func(x, y int) color.Color {
		if x < 32 {
			return color.NRGBA{}
		}
		return color.NRGBA{A: 255}
	})
	for _, tc := range []struct {
		name              string
		image, mask       []byte
		message, strength string
	}{
		{name: "an 8-bit image past 4096x4096", image: pngHeader(4097, 4096, 8, 0), message: "image must be a PNG, JPEG or WebP image of at most 16777216 pixels"},
		{name: "a 16-bit image past half of it", image: pngHeader(2897, 2897, 16, 0), message: "image must be a PNG, JPEG or WebP image of at most 8388608 pixels"},
		{name: "a 16-bit mask past half of it", image: area, mask: pngHeader(2897, 2897, 16, 0), message: "mask must be a PNG, JPEG or WebP image of at most 8388608 pixels"},
		{name: "an interlaced image past half of it", image: pngHeader(2897, 2897, 8, 1), message: "image must be a PNG, JPEG or WebP image of at most 8388608 pixels"},
		{name: "an image past 65535 pixels a side", image: testImage(65536, 1, solid(color.White)), message: "image must be a PNG, JPEG or WebP image of at most 16777216 pixels and 65535 pixels a side"},
		{name: "a progressive 4:4:4 JPEG past 15 bytes a pixel", image: jpegHeader(2116, 2116, 0xc2, 0x11, 0x11, 0x11), message: "image must be a PNG, JPEG or WebP image of at most 4473924 pixels"},
		{name: "a progressive 4:2:0 JPEG mask past 7.5 bytes a pixel", image: area, mask: jpegHeader(3000, 3000, 0xc2, 0x22, 0x11, 0x11), message: "mask must be a PNG, JPEG or WebP image of at most 8947848 pixels"},
		// Its header reads; it fails to decode.
		{name: "a baseline 4:2:0 JPEG of that size", image: jpegHeader(3000, 3000, 0xc0, 0x22, 0x11, 0x11), message: "image must be a PNG, JPEG or WebP image of at most 16777216 pixels"},
		{name: "a lossless WebP past half of it", image: losslessWebPHeader(2897, 2897), message: "image must be a PNG, JPEG or WebP image of at most 8388608 pixels"},
		// pngHeader(64, 64, 8, 0) reads as an image but does not decode.
		{name: "the mask before the source", image: pngHeader(64, 64, 8, 0), mask: testImage(64, 64, solid(color.Black)), message: "mask selects no area"},
		{name: "the strength before the source", image: pngHeader(64, 64, 8, 0), mask: area, strength: "5", message: "strength must be between"},
		{name: "the source last", image: pngHeader(64, 64, 8, 0), mask: area, message: "image must be a PNG, JPEG or WebP image of at most 16777216 pixels"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			intent := GenerationIntent{Model: "nai-diffusion-4-5-full", Image: tc.image, Mask: tc.mask}
			if tc.strength != "" {
				intent.Extras = map[string]json.RawMessage{"strength": raw(tc.strength)}
			}
			assert.Contains(t, buildRejected(t, intent), tc.message)
		})
	}
	edit := GenerationIntent{Model: "nai-diffusion-4-5-full", N: 1, Image: area, Mask: area, Size: "64x64"}
	_, parameters := buildParameters(t, edit)
	assert.NotEmpty(t, parameters["image"])

	// Every build gave back the memory it took. While other work holds all
	// of it, a header is still rejected and a generation without images is
	// still built at once; an edit waits, and ends when its client leaves.
	require.True(t, imageWork.TryAcquire(imageWorkBudget), "builds gave back the memory they took")
	left, leave := context.WithCancel(context.Background())
	leave()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequestWithContext(left, http.MethodPost, "/v1/images/edits", nil)
	assert.Contains(t, buildRejected(t, GenerationIntent{Model: "nai-diffusion-4-5-full", Image: pngHeader(4097, 4096, 8, 0)}), "at most 16777216 pixels")
	generation, apiErr := BuildGeneration(c, GenerationIntent{Model: "nai-diffusion-4-5-full", N: 1, Prompt: "x"})
	assert.Nil(t, apiErr)
	assert.NotNil(t, generation)
	generation, apiErr = BuildGeneration(c, edit)
	imageWork.Release(imageWorkBudget)
	assert.Nil(t, generation)
	require.NotNil(t, apiErr)
	assert.Contains(t, apiErr.Error(), context.Canceled.Error())
	assert.True(t, types.IsSkipRetryError(apiErr), "its client left")

	// An edit reserves the memory its work holds and runs once that much is
	// free: the decoded image and mask at 4 bytes a pixel, the resize's
	// columns (as wide as the canvas and as high as the crop of the image),
	// and three RGBA canvases. With a byte less free it waits (TryAcquire(0)
	// fails only while a request waits); that byte lets it run. The 64x64
	// mask is 16384 bytes in every case; the canvas and the crop differ.
	for _, tc := range []struct {
		name     string
		image    []byte
		size     string
		reserved int64
	}{
		// 65536 + 16384 + 4*64*(128 crop rows + 3*64) = 163840.
		{name: "square image on a square canvas", image: testImage(128, 128, solid(color.White)), size: "64x64", reserved: 163840},
		// The crop of a square image for a 64x128 canvas is 64 wide and 128
		// high: 65536 + 16384 + 4*64*(128 + 3*128) = 212992.
		{name: "portrait canvas", image: testImage(128, 128, solid(color.White)), size: "64x128", reserved: 212992},
		// For a 128x64 canvas it is 128 wide and 64 high:
		// 65536 + 16384 + 4*128*(64 + 3*64) = 212992.
		{name: "landscape canvas", image: testImage(128, 128, solid(color.White)), size: "128x64", reserved: 212992},
		// A 64x256 image crops to its 64x64 centre: the columns cover the
		// crop's 64 rows, not the image's 256. 65536 + 16384 + 4*64*(64 +
		// 3*64) = 147456.
		{name: "tall image on a square canvas", image: testImage(64, 256, solid(color.White)), size: "64x64", reserved: 147456},
	} {
		t.Run("reserves its work: "+tc.name, func(t *testing.T) {
			held := imageWorkBudget - tc.reserved + 1
			require.True(t, imageWork.TryAcquire(held))
			waiting, stop := context.WithCancel(context.Background())
			defer stop()
			client, _ := gin.CreateTestContext(httptest.NewRecorder())
			client.Request = httptest.NewRequestWithContext(waiting, http.MethodPost, "/v1/images/edits", nil)
			sized := GenerationIntent{Model: "nai-diffusion-4-5-full", N: 1, Image: tc.image, Mask: area, Size: tc.size}
			built := make(chan *types.NewAPIError, 1)
			go func() {
				_, buildErr := BuildGeneration(client, sized)
				built <- buildErr
			}()
			for imageWork.TryAcquire(0) {
				select {
				case buildErr := <-built:
					imageWork.Release(held)
					require.Failf(t, "the edit ran with a byte less than it reserves free", "error: %v", buildErr)
				default:
					runtime.Gosched()
				}
			}
			imageWork.Release(1)
			ran := imageWork.TryAcquire(0)
			if !ran {
				stop()
			}
			buildErr := <-built
			imageWork.Release(held - 1)
			require.True(t, ran, "a byte more let the edit run")
			assert.Nil(t, buildErr)
			require.True(t, imageWork.TryAcquire(imageWorkBudget), "the edit gave back the memory it took")
			imageWork.Release(imageWorkBudget)
		})
	}

	// Red | green | blue thirds of 6144x2048: the 2048x2048 green centre of
	// a square canvas.
	thirds := image.NewRGBA(image.Rect(0, 0, 6144, 2048))
	for i := 0; i < len(thirds.Pix); i += 4 {
		// R, G or B by third, opaque.
		thirds.Pix[i+i/4%6144/2048] = 255
		thirds.Pix[i+3] = 255
	}
	resized := coverResize(thirds, coverCrop(thirds.Bounds(), 64, 64), 64, 64)
	for _, point := range []image.Point{{0, 0}, {63, 63}, {32, 32}} {
		assert.Equal(t, color.RGBA{G: 255, A: 255}, resized.RGBAAt(point.X, point.Y), "the centre at %v", point)
	}

	// The bands of the resize give what one CatmullRom call gives, to the
	// rounding of the 8-bit columns between its passes: no seams. (The
	// columns also clip the kernel's overshoot past black or white, which
	// one call keeps until the end; this pattern stays clear of both.)
	pattern := image.NewRGBA(image.Rect(0, 0, 1536, 1024))
	for i := 0; i < len(pattern.Pix); i += 4 {
		x, y := i/4%1536, i/4/1536
		pattern.Pix[i], pattern.Pix[i+1], pattern.Pix[i+2], pattern.Pix[i+3] = byte(64+x*3%128), byte(64+y*5%128), byte(64+(x^y)*7%128), 255
	}
	crop := coverCrop(pattern.Bounds(), 1024, 768)
	whole := image.NewRGBA(image.Rect(0, 0, 1024, 768))
	draw.CatmullRom.Scale(whole, whole.Bounds(), pattern, crop, draw.Src, nil)
	banded := coverResize(pattern, crop, 1024, 768)
	largest := 0
	for i := range whole.Pix {
		largest = max(largest, int(whole.Pix[i])-int(banded.Pix[i]), int(banded.Pix[i])-int(whole.Pix[i]))
	}
	assert.LessOrEqual(t, largest, 1, "the largest difference of a channel")

	// A 4096x4096 image on a 1728x1728 canvas: its columns (1728x4096) and the
	// canvas, 39 MiB; one call would hold 216 MiB more. TotalAlloc counts what
	// every goroutine allocates, and the scaler's sync.Pool keeps the band
	// buffer it is given back for the P it was given back on. Any preemption
	// can move the resize to another P between two bands (more often under
	// CPU load; a collection is only one cause), and there that buffer is out
	// of reach, so the scaler allocates another (about 1 MiB). Both only add,
	// so the least of three runs is what the resize itself allocates; the
	// collection before each run only keeps collections out of the
	// measurement. (Under the race detector sync.Pool also drops a quarter of
	// the band buffers it is given back, which are then allocated again.)
	build, _ := debug.ReadBuildInfo()
	if build == nil || !slices.Contains(build.Settings, debug.BuildSetting{Key: "-race", Value: "true"}) {
		large := image.NewRGBA(image.Rect(0, 0, 4096, 4096))
		var allocated []uint64
		for range 3 {
			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			coverResize(large, large.Bounds(), 1728, 1728)
			runtime.ReadMemStats(&after)
			allocated = append(allocated, after.TotalAlloc-before.TotalAlloc)
		}
		assert.Less(t, slices.Min(allocated), uint64(4*1728*(4096+1728)+4<<20), "allocated for a 1728x1728 canvas, the least of %v", allocated)
	}

	// A 16-bit black-and-white mask: 65,536 pixels read in two passes.
	halves := image.NewNRGBA64(image.Rect(0, 0, 256, 256))
	for y := range 256 {
		for x := range 256 {
			halves.SetNRGBA64(x, y, color.NRGBA64{R: uint16(x / 128 * 0xffff), G: uint16(x / 128 * 0xffff), B: uint16(x / 128 * 0xffff), A: 0xffff})
		}
	}
	var encoded string
	allocations := testing.AllocsPerRun(1, func() {
		var ok bool
		encoded, ok = novelAIMask(halves, halves.Bounds(), 256, 256)
		require.True(t, ok)
	})
	assert.Less(t, allocations, float64(1_000), "not one a pixel")
	mask := decodedBase64Image(t, encoded)
	r, _, _, _ := mask.At(0, 0).RGBA()
	assert.Zero(t, r, "black keeps")
	r, _, _, _ = mask.At(255, 0).RGBA()
	assert.Equal(t, uint32(0xffff), r, "white repaints")
}

// NovelAI's /ai/generate-image answers with a zip of the images (or JSON, or
// one bare image); only image payloads count. The client gets each image in
// the format it asked for: jpeg is transcoded with the alpha on white, png
// when NovelAI sent another format, webp as NovelAI encoded it.
func TestParseAndRenderImages(t *testing.T) {
	first := testImage(8, 8, solid(color.NRGBA{R: 255, A: 255}))
	second := testImage(8, 8, solid(color.NRGBA{A: 0}))
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	for name, data := range map[string][]byte{"image_0.png": first, "notes.txt": []byte("not an image")} {
		entry, err := writer.Create(name)
		require.NoError(t, err)
		_, err = entry.Write(data)
		require.NoError(t, err)
	}
	entry, err := writer.Create("image_1.png")
	require.NoError(t, err)
	_, err = entry.Write(second)
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	images, err := ParseImages(archive.Bytes())
	require.NoError(t, err)
	require.Len(t, images, 2)
	assert.Equal(t, second, images[1], "archive order")
	images, err = ParseImages([]byte(`{"images":[{"image":"` + base64.StdEncoding.EncodeToString(first) + `"},{"image":""},{"seed":3}]}`))
	require.NoError(t, err)
	assert.Equal(t, [][]byte{first}, images, "payload-less entries count nothing")
	images, err = ParseImages(first)
	require.NoError(t, err)
	assert.Len(t, images, 1)
	images, err = ParseImages([]byte(`{"statusCode":500,"message":"Error generating image"}`))
	require.NoError(t, err)
	assert.Empty(t, images)
	_, err = ParseImages([]byte("<html>"))
	assert.Error(t, err)

	rendered, format, err := RenderImage(second, formatJPEG, 90)
	require.NoError(t, err)
	assert.Equal(t, formatJPEG, format)
	decoded, err := jpeg.Decode(bytes.NewReader(rendered))
	require.NoError(t, err)
	r, g, b, _ := decoded.At(4, 4).RGBA()
	assert.Greater(t, min(r, g, b), uint32(0xf000), "transparency is flattened onto white")
	rendered, format, err = RenderImage(first, formatPNG, 100)
	require.NoError(t, err)
	assert.Equal(t, formatPNG, format)
	assert.Equal(t, first, rendered, "a PNG goes out as NovelAI sent it")
	webpImage, err := base64.StdEncoding.DecodeString("UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA==")
	require.NoError(t, err)
	rendered, format, err = RenderImage(webpImage, formatWebP, 100)
	require.NoError(t, err)
	assert.Equal(t, formatWebP, format)
	assert.Equal(t, webpImage, rendered)
	rendered, format, err = RenderImage(webpImage, formatPNG, 100)
	require.NoError(t, err)
	assert.Equal(t, formatPNG, format, "a WebP NovelAI sent for a PNG request is transcoded")
	assert.Equal(t, formatPNG, SniffImageFormat(rendered))
}

// resetGenerationQueue restores the generation queue's globals after a test
// that uses them, which must have released every key it took.
func resetGenerationQueue(t *testing.T) {
	t.Helper()
	require.NoError(t, i18n.Init())
	savedMaxWait, savedCooldown := generationMaxWait, generationCooldown
	t.Cleanup(func() {
		generationLinesMu.Lock()
		assert.Empty(t, generationLines, "every key the test took was released")
		generationRefused = map[[sha256.Size]byte]time.Time{}
		generationStopped = false
		generationLinesMu.Unlock()
		generationMaxWait, generationCooldown = savedMaxWait, savedCooldown
	})
}

// hold takes a key of info's channel for a generation, as a request's first
// hold does.
func hold(c *gin.Context, info *relaycommon.RelayInfo) (func(), *types.NewAPIError) {
	return holdGeneration(c, info, channelKeyChoice(info), time.Now().Add(generationMaxWait))
}

// queuedRequest is a client request that lasts as long as ctx.
func queuedRequest(ctx context.Context) *gin.Context {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/images/generations", nil)
	return c
}

// officialKey is a request for key on a single-key NovelAI channel on
// NovelAI's host with the given queue limit per key (nil: the default).
func officialKey(key string, limit *int) *relaycommon.RelayInfo {
	return &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{
		ChannelType: constant.ChannelTypeNovelAI, ChannelBaseUrl: "https://image.novelai.net", ApiKey: key,
		ChannelOtherSettings: dto.ChannelOtherSettings{NovelAIQueueLimit: limit},
	}}
}

// waitingFor is how many requests wait for key, or -1 while it is free.
func waitingFor(key string) int {
	generationLinesMu.Lock()
	defer generationLinesMu.Unlock()
	line, held := generationLines[sha256.Sum256([]byte(key))]
	if !held {
		return -1
	}
	return line.waiting.Len()
}

// keyIsFree takes key and gives it back at once when nobody holds it, and
// tells whether it could; it never waits.
func keyIsFree(key string) bool {
	ticket, err := enterGenerationLine([]generationKey{{key: key}}, nil, 0, "", 0)
	if err != nil {
		return false
	}
	releaseGenerationKey(ticket.id)
	return true
}

// grantedKey is what a waiter got when its wait ended.
type grantedKey struct {
	position int
	release  func()
	err      error
}

// awaitGrant is the next waiter's grant, failing the test after 5 s.
func awaitGrant(t *testing.T, grants <-chan grantedKey) grantedKey {
	t.Helper()
	select {
	case grant := <-grants:
		return grant
	case <-time.After(5 * time.Second):
		require.FailNow(t, "no waiter got the key")
		return grantedKey{}
	}
}

// rejectedAtOnce is the error of a hold that must fail without waiting,
// failing the test after 5 s.
func rejectedAtOnce(t *testing.T, info *relaycommon.RelayInfo) *types.NewAPIError {
	t.Helper()
	rejected := make(chan *types.NewAPIError, 1)
	go func() {
		release, apiErr := hold(queuedRequest(context.Background()), info)
		if apiErr == nil {
			release()
		}
		rejected <- apiErr
	}()
	select {
	case apiErr := <-rejected:
		require.NotNil(t, apiErr, "the hold took the key")
		return apiErr
	case <-time.After(5 * time.Second):
		require.FailNow(t, "a request past the limit waited")
		return nil
	}
}

// On NovelAI's own host one key generates one request at a time, and the
// requests that find it busy get it in the order they came: a release hands
// the key to the head of its line, so a newcomer never takes it first. A
// client that leaves stops waiting; a closed response body and the end of the
// client's request release the key. Other keys have their own line, and
// other hosts are not queued.
func TestGenerationQueueServesAKeyInArrivalOrder(t *testing.T) {
	resetGenerationQueue(t)
	key := []generationKey{{key: "pst-fifo"}}
	holder, err := enterGenerationLine(key, nil, 0, "", 10)
	require.NoError(t, err)
	assert.Zero(t, holder.position, "the key was free")
	release, err := holder.wait(context.Background(), time.Now().Add(generationMaxWait))
	require.NoError(t, err)

	grants := make(chan grantedKey)
	for want := 1; want <= 3; want++ {
		ticket, err := enterGenerationLine(key, nil, 0, "", 10)
		require.NoError(t, err)
		require.Equal(t, want, ticket.position)
		go func() {
			release, err := ticket.wait(context.Background(), time.Now().Add(generationMaxWait))
			grants <- grantedKey{ticket.position, release, err}
		}()
	}
	other, err := enterGenerationLine([]generationKey{{key: "pst-fifo-other"}}, nil, 0, "", 10)
	require.NoError(t, err)
	assert.Nil(t, other.waiter, "another key has its own line")
	releaseGenerationKey(other.id)

	for want := 1; want <= 3; want++ {
		release()
		_, err := enterGenerationLine(key, nil, 0, "", 0)
		assert.ErrorIs(t, err, errGenerationQueueFull, "the key went to the head of its line, not to whoever comes next")
		grant := awaitGrant(t, grants)
		require.NoError(t, grant.err)
		assert.Equal(t, want, grant.position, "first come, first served")
		release = grant.release
	}
	release()
	assert.Equal(t, -1, waitingFor("pst-fifo"), "a key nobody waits for is free")

	official := officialKey("pst-fifo", common.GetPointer(0))
	release, apiErr := hold(queuedRequest(context.Background()), official)
	require.Nil(t, apiErr)
	forwarder := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeNovelAI, ChannelBaseUrl: "http://10.0.0.2:3585", ApiKey: "pst-fifo"}}
	releaseForwarder, apiErr := hold(queuedRequest(context.Background()), forwarder)
	require.Nil(t, apiErr, "a forwarder queues for itself")
	releaseForwarder()

	ctx, cancel := context.WithCancel(context.Background())
	left := make(chan *types.NewAPIError)
	go func() {
		_, apiErr := hold(queuedRequest(ctx), officialKey("pst-fifo", nil))
		left <- apiErr
	}()
	assert.Eventually(t, func() bool { return waitingFor("pst-fifo") == 1 }, 5*time.Second, time.Millisecond)
	cancel()
	apiErr = <-left
	require.NotNil(t, apiErr, "a client that left stops waiting")
	assert.Equal(t, context.Canceled.Error(), apiErr.Error())
	assert.Equal(t, 0, waitingFor("pst-fifo"), "and leaves the line")

	// A response body closing releases the key for the next request, also
	// while NovelAI is still answering.
	answering, _ := io.Pipe()
	body := newGenerationBody(answering, release)
	require.NoError(t, body.Close())
	require.NoError(t, body.Close())
	next, apiErr := hold(queuedRequest(context.Background()), official)
	require.Nil(t, apiErr)

	// The end of the client's request releases a key nothing closed.
	ended, end := context.WithCancel(context.Background())
	next()
	_, apiErr = hold(queuedRequest(ended), official)
	require.Nil(t, apiErr)
	end()
	assert.Eventually(t, func() bool { return keyIsFree("pst-fifo") }, 5*time.Second, time.Millisecond)
}

// The channel's queue limit per key is how many requests may wait for a busy
// key, the generating one aside: unset or negative is 10, 0 is no waiting,
// and a stored value above 100 acts as 100. One more fails at once, without
// waiting for anyone, with a 429 another channel may take. The limit of the
// request's channel applies to it, so an edited limit applies to new
// arrivals and leaves the requests already waiting in their place.
func TestGenerationQueueLimit(t *testing.T) {
	resetGenerationQueue(t)
	for _, tc := range []struct {
		name    string
		limit   *int
		waiting int
	}{
		{"unset", nil, 10},
		{"negative", common.GetPointer(-1), 10},
		{"no waiting", common.GetPointer(0), 0},
		{"three", common.GetPointer(3), 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := "pst-limit-" + tc.name
			info := officialKey(key, tc.limit)
			release, apiErr := hold(queuedRequest(context.Background()), info)
			require.Nil(t, apiErr, "a free key is taken whatever the limit")
			var waiters sync.WaitGroup
			cancels := make([]context.CancelFunc, 0, tc.waiting)
			for n := 1; n <= tc.waiting; n++ {
				ctx, cancel := context.WithCancel(context.Background())
				cancels = append(cancels, cancel)
				waiters.Go(func() {
					_, apiErr := hold(queuedRequest(ctx), officialKey(key, tc.limit))
					if assert.NotNil(t, apiErr) {
						assert.Equal(t, context.Canceled.Error(), apiErr.Error())
					}
				})
				require.Eventually(t, func() bool { return waitingFor(key) == n }, 5*time.Second, time.Millisecond)
			}

			apiErr = rejectedAtOnce(t, officialKey(key, tc.limit))
			assert.Equal(t, http.StatusTooManyRequests, apiErr.StatusCode)
			assert.Equal(t, types.ErrorCodeNovelAIKeyBusy, apiErr.GetErrorCode())
			assert.False(t, types.IsSkipRetryError(apiErr), "another channel may take it")
			assert.Equal(t, i18n.Translate("", i18n.MsgNovelAIQueueFull), apiErr.Error())
			assert.Equal(t, tc.waiting, waitingFor(key))

			for _, cancel := range cancels {
				cancel()
			}
			waiters.Wait()
			release()
		})
	}
	assert.Equal(t, 100, (&dto.ChannelOtherSettings{NovelAIQueueLimit: common.GetPointer(5000)}).EffectiveNovelAIQueueLimit())

	t.Run("an edited limit applies to new arrivals", func(t *testing.T) {
		const key = "pst-limit-edited"
		release, apiErr := hold(queuedRequest(context.Background()), officialKey(key, common.GetPointer(5)))
		require.Nil(t, apiErr)
		grants := make(chan grantedKey)
		for n := 1; n <= 3; n++ {
			go func() {
				release, apiErr := hold(queuedRequest(context.Background()), officialKey(key, common.GetPointer(5)))
				grant := grantedKey{position: n, release: release}
				if apiErr != nil {
					grant.err = apiErr
				}
				grants <- grant
			}()
			require.Eventually(t, func() bool { return waitingFor(key) == n }, 5*time.Second, time.Millisecond)
		}
		apiErr = rejectedAtOnce(t, officialKey(key, common.GetPointer(2)))
		assert.Equal(t, types.ErrorCodeNovelAIKeyBusy, apiErr.GetErrorCode(), "three wait, more than the new limit")
		for n := 1; n <= 3; n++ {
			release()
			grant := awaitGrant(t, grants)
			require.NoError(t, grant.err)
			assert.Equal(t, n, grant.position, "the waiters keep their place")
			release = grant.release
		}
		release()
	})
}

// A request that stops waiting leaves its line: it gets its client's error,
// and the key goes to the next in line. A turn that comes as the client
// leaves passes the key on, so a turn is never lost and the key is never
// held twice. A wait ends after generationMaxWait with a retryable 429. At
// shutdown every waiting request, and every later one, gets a 503 that is
// final and never reaches NovelAI, while the request generating finishes.
func TestGenerationQueueCancellation(t *testing.T) {
	resetGenerationQueue(t)

	t.Run("a waiter that leaves", func(t *testing.T) {
		const key = "pst-cancel-leave"
		release, apiErr := hold(queuedRequest(context.Background()), officialKey(key, nil))
		require.Nil(t, apiErr)
		grants := make(chan grantedKey)
		leave, cancel := context.WithCancel(context.Background())
		for n := 1; n <= 3; n++ {
			ctx := context.Background()
			if n == 2 {
				ctx = leave
			}
			go func() {
				release, apiErr := hold(queuedRequest(ctx), officialKey(key, nil))
				grant := grantedKey{position: n, release: release}
				if apiErr != nil {
					grant.err = apiErr
				}
				grants <- grant
			}()
			require.Eventually(t, func() bool { return waitingFor(key) == n }, 5*time.Second, time.Millisecond)
		}
		cancel()
		left := awaitGrant(t, grants)
		assert.Equal(t, 2, left.position)
		assert.EqualError(t, left.err, context.Canceled.Error())
		assert.Equal(t, 2, waitingFor(key), "it left the line")
		for _, want := range []int{1, 3} {
			release()
			grant := awaitGrant(t, grants)
			require.NoError(t, grant.err)
			assert.Equal(t, want, grant.position)
			release = grant.release
		}
		release()
		assert.Equal(t, -1, waitingFor(key))
	})

	// The turn and the cancellation are both there before the waiter looks,
	// so its select takes either: over 20 rounds it takes the cancellation
	// in some, and must then pass the key on.
	t.Run("a turn that comes as the client leaves", func(t *testing.T) {
		key := []generationKey{{key: "pst-cancel-race"}}
		left := 0
		for range 20 {
			holder, err := enterGenerationLine(key, nil, 0, "", 10)
			require.NoError(t, err)
			release, err := holder.wait(context.Background(), time.Now().Add(generationMaxWait))
			require.NoError(t, err)
			waiter, err := enterGenerationLine(key, nil, 0, "", 10)
			require.NoError(t, err)
			ctx, cancel := context.WithCancel(context.Background())
			release()
			cancel()
			granted, err := waiter.wait(ctx, time.Now().Add(generationMaxWait))
			if err != nil {
				assert.ErrorIs(t, err, context.Canceled)
				left++
			} else {
				granted()
			}
			require.True(t, keyIsFree("pst-cancel-race"), "the key is free once both are done")
		}
		assert.Positive(t, left, "the cancellation won some rounds")
	})

	t.Run("a wait past generationMaxWait", func(t *testing.T) {
		generationMaxWait = 20 * time.Millisecond
		t.Cleanup(func() { generationMaxWait = 30 * time.Minute })
		const key = "pst-cancel-timeout"
		release, apiErr := hold(queuedRequest(context.Background()), officialKey(key, nil))
		require.Nil(t, apiErr)
		_, apiErr = hold(queuedRequest(context.Background()), officialKey(key, nil))
		require.NotNil(t, apiErr)
		assert.Equal(t, http.StatusTooManyRequests, apiErr.StatusCode)
		assert.Equal(t, types.ErrorCodeNovelAIKeyBusy, apiErr.GetErrorCode())
		assert.False(t, types.IsSkipRetryError(apiErr))
		assert.Equal(t, i18n.Translate("", i18n.MsgNovelAIQueueTimeout, map[string]any{"Minutes": 0}), apiErr.Error())
		assert.Equal(t, 0, waitingFor(key), "it left the line")
		release()
		assert.Equal(t, -1, waitingFor(key))
	})

	t.Run("shutdown", func(t *testing.T) {
		t.Cleanup(func() {
			generationLinesMu.Lock()
			generationStopped = false
			generationLinesMu.Unlock()
		})
		const key = "pst-cancel-stop"
		release, apiErr := hold(queuedRequest(context.Background()), officialKey(key, nil))
		require.Nil(t, apiErr)
		grants := make(chan grantedKey)
		for n := 1; n <= 2; n++ {
			go func() {
				release, apiErr := hold(queuedRequest(context.Background()), officialKey(key, nil))
				grant := grantedKey{position: n, release: release}
				if apiErr != nil {
					grant.err = apiErr
				}
				grants <- grant
			}()
			require.Eventually(t, func() bool { return waitingFor(key) == n }, 5*time.Second, time.Millisecond)
		}

		StopGenerationQueues()

		stoppedMessage := i18n.Translate("", i18n.MsgNovelAIQueueStopped)
		for range 2 {
			grant := awaitGrant(t, grants)
			var apiErr *types.NewAPIError
			require.ErrorAs(t, grant.err, &apiErr)
			assert.Nil(t, grant.release)
			assert.Equal(t, http.StatusServiceUnavailable, apiErr.StatusCode)
			assert.Equal(t, types.ErrorCodeNovelAIKeyBusy, apiErr.GetErrorCode())
			assert.True(t, types.IsSkipRetryError(apiErr), "the server that would retry it is stopping")
			assert.Equal(t, stoppedMessage, apiErr.Error())
		}
		_, apiErr = hold(queuedRequest(context.Background()), officialKey("pst-cancel-stop-free", nil))
		require.NotNil(t, apiErr, "a free key takes no new generation either")
		assert.Equal(t, http.StatusServiceUnavailable, apiErr.StatusCode)
		assert.Equal(t, stoppedMessage, apiErr.Error())
		release()
		assert.Equal(t, -1, waitingFor(key), "the generating request finished, and nothing was granted")
	})
}

// occupy holds key for another request and queues waiting more behind it,
// and returns what gives them all up again.
func occupy(t *testing.T, key string, waiting int) func() {
	t.Helper()
	holder, err := enterGenerationLine([]generationKey{{key: key}}, nil, 0, "", dto.NovelAIQueueLimitMax)
	require.NoError(t, err)
	require.Nil(t, holder.waiter, "%s was free", key)
	waiters := make([]*generationTicket, waiting)
	for i := range waiters {
		waiters[i], err = enterGenerationLine([]generationKey{{key: key}}, nil, 0, "", dto.NovelAIQueueLimitMax)
		require.NoError(t, err)
	}
	return func() {
		left, leave := context.WithCancel(context.Background())
		leave()
		for _, waiter := range waiters {
			_, err := waiter.wait(left, time.Now().Add(generationMaxWait))
			require.ErrorIs(t, err, context.Canceled)
		}
		releaseGenerationKey(holder.id)
	}
}

// A multi-key channel sends a request to its least loaded key (holding and
// waiting, across every channel with the same key) that has room in its line,
// and to a key NovelAI refused (401, 402, 403 or 429) only when no other has
// room, for generationCooldown. Ties go to the distributor's pick, then to
// the next tie after it under polling, a random tie under random, and the
// first tie otherwise. A request fails only when every key's line is full. A
// key a 402 marked out of Anlas is not offered at all for a request not known
// to cost less than NovelAI refused there, whatever the free fallback. Before
// all of that the keys with room are ranked (keyRank): a key on which the
// call is free while its line has room, then a key not read yet, and a key
// on which it costs Anlas last; the rules above apply within the class.
func TestGenerationQueuePicksTheLeastLoadedKey(t *testing.T) {
	resetGenerationQueue(t)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	answer := func(key string, status int) {
		// From another channel with the same key.
		noteGenerationAnswer(c, &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{ChannelId: 7, ApiKey: key}}, status)
	}
	for _, tc := range []struct {
		name      string
		busy      map[string]int // key → requests waiting behind its holder
		answers   []string       // "key status", in order
		cooldown  time.Duration
		preferred int
		mode      constant.MultiKeyMode
		limit     int
		chosen    []string // the keys the choice may be
		queued    bool
		full      bool
		ranks     map[string]int // key → rank; nil ranks every key alike
	}{
		{name: "all idle: the distributor's pick", preferred: 1, mode: constant.MultiKeyModePolling, limit: 1, chosen: []string{"b"}},
		{name: "polling passes over a busy pick", busy: map[string]int{"a": 0}, preferred: 0, mode: constant.MultiKeyModePolling, limit: 1, chosen: []string{"b"}},
		{name: "polling takes the next tie after the pick", busy: map[string]int{"b": 0}, preferred: 1, mode: constant.MultiKeyModePolling, limit: 1, chosen: []string{"c"}},
		{name: "polling wraps around", busy: map[string]int{"c": 0}, preferred: 2, mode: constant.MultiKeyModePolling, limit: 1, chosen: []string{"a"}},
		{name: "random takes a tie", busy: map[string]int{"a": 0}, preferred: 0, mode: constant.MultiKeyModeRandom, limit: 1, chosen: []string{"b", "c"}},
		{name: "any other mode takes the first tie", busy: map[string]int{"a": 0}, preferred: -1, limit: 1, chosen: []string{"b"}},
		{name: "the least loaded key with room", busy: map[string]int{"a": 1, "b": 0, "c": 2}, preferred: 0, mode: constant.MultiKeyModePolling, limit: 3, chosen: []string{"b"}, queued: true},
		{name: "a key shared with another channel counts its load", busy: map[string]int{"a": 0, "b": 1, "c": 1}, preferred: 1, mode: constant.MultiKeyModePolling, limit: 3, chosen: []string{"a"}, queued: true},
		{name: "every line full", busy: map[string]int{"a": 1, "b": 1, "c": 1}, preferred: 0, mode: constant.MultiKeyModePolling, limit: 1, full: true},
		{name: "a refused key waits behind the others", busy: map[string]int{"a": 0, "c": 0}, answers: []string{"b 402"}, preferred: 1, mode: constant.MultiKeyModePolling, limit: 1, chosen: []string{"c"}, queued: true},
		{name: "a refused key takes the overflow", busy: map[string]int{"a": 1, "c": 1}, answers: []string{"b 429"}, preferred: 0, mode: constant.MultiKeyModePolling, limit: 1, chosen: []string{"b"}},
		{name: "a refusal of every key with room", busy: map[string]int{"c": 1}, answers: []string{"a 401", "b 403"}, preferred: -1, limit: 1, chosen: []string{"a"}},
		{name: "a success clears a refusal", busy: map[string]int{"a": 0, "c": 0}, answers: []string{"b 402", "b 201"}, preferred: 1, mode: constant.MultiKeyModePolling, limit: 1, chosen: []string{"b"}},
		{name: "a refusal ends after generationCooldown", busy: map[string]int{"a": 0, "c": 0}, answers: []string{"b 402"}, preferred: 1, mode: constant.MultiKeyModePolling, limit: 1, chosen: []string{"b"}},
		{name: "other answers leave a refusal", busy: map[string]int{"a": 0, "c": 0}, answers: []string{"b 402", "b 400", "b 500"}, preferred: 1, mode: constant.MultiKeyModePolling, limit: 1, chosen: []string{"c"}, queued: true},
		{name: "other answers refuse nothing", busy: map[string]int{"a": 0, "c": 0}, answers: []string{"b 400", "b 500"}, preferred: 1, mode: constant.MultiKeyModePolling, limit: 1, chosen: []string{"b"}},
		{name: "a free key's line beats an idle unknown key", busy: map[string]int{"a": 0}, ranks: map[string]int{"a": 0, "b": 1, "c": 2}, preferred: 1, mode: constant.MultiKeyModePolling, limit: 1, chosen: []string{"a"}, queued: true},
		{name: "a full free line passes to the unknown key", busy: map[string]int{"a": 1}, ranks: map[string]int{"a": 0, "b": 1, "c": 2}, preferred: 0, mode: constant.MultiKeyModePolling, limit: 1, chosen: []string{"b"}},
		{name: "the paid key only when the others are full", busy: map[string]int{"a": 1, "b": 1}, ranks: map[string]int{"a": 0, "b": 1, "c": 2}, preferred: 0, mode: constant.MultiKeyModePolling, limit: 1, chosen: []string{"c"}},
		{name: "the cooldown within the class", ranks: map[string]int{"a": 0, "b": 0, "c": 1}, answers: []string{"a 429"}, preferred: 0, mode: constant.MultiKeyModePolling, limit: 1, chosen: []string{"b"}},
		{name: "a refused free key still beats an unknown key", ranks: map[string]int{"a": 0, "b": 1, "c": 1}, answers: []string{"a 429"}, preferred: 1, mode: constant.MultiKeyModePolling, limit: 1, chosen: []string{"a"}},
		{name: "polling within the class", ranks: map[string]int{"a": 1, "b": 0, "c": 0}, preferred: 0, mode: constant.MultiKeyModePolling, limit: 1, chosen: []string{"b"}},
		{name: "random within the class", ranks: map[string]int{"a": 0, "b": 0, "c": 1}, preferred: -1, mode: constant.MultiKeyModeRandom, limit: 1, chosen: []string{"a", "b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			generationCooldown = time.Minute
			if tc.name == "a refusal ends after generationCooldown" {
				generationCooldown = 0
			}
			prefix := "pst-pick-" + strings.ReplaceAll(tc.name, " ", "-") + "-"
			for key, waiting := range tc.busy {
				t.Cleanup(occupy(t, prefix+key, waiting))
			}
			for _, answered := range tc.answers {
				key, status, _ := strings.Cut(answered, " ")
				code, err := strconv.Atoi(status)
				require.NoError(t, err)
				answer(prefix+key, code)
			}
			keys := []generationKey{{index: 0, key: prefix + "a"}, {index: 1, key: prefix + "b"}, {index: 2, key: prefix + "c"}}
			var ranks []int
			if tc.ranks != nil {
				ranks = []int{tc.ranks["a"], tc.ranks["b"], tc.ranks["c"]}
			}

			ticket, err := enterGenerationLine(keys, ranks, tc.preferred, tc.mode, tc.limit)

			if tc.full {
				require.ErrorIs(t, err, errGenerationQueueFull)
				return
			}
			require.NoError(t, err)
			chosen := strings.TrimPrefix(ticket.key.key, prefix)
			assert.Contains(t, tc.chosen, chosen)
			assert.Equal(t, int(chosen[0]-'a'), ticket.key.index)
			assert.Equal(t, tc.queued, ticket.waiter != nil)
			if ticket.waiter != nil {
				left, leave := context.WithCancel(context.Background())
				leave()
				_, err := ticket.wait(left, time.Now().Add(generationMaxWait))
				require.ErrorIs(t, err, context.Canceled)
				return
			}
			releaseGenerationKey(ticket.id)
		})
	}

	// The keys a request offers (keysToTry): a key a 402 marked out of Anlas
	// is left out for a request not known to cost less than the cheapest one
	// NovelAI refused on it (priced from the call as sent), whatever the free
	// fallback; a cheaper request may go to it as to any other key.
	t.Run("a multi-key channel skips its keys out of Anlas for what they cannot pay", func(t *testing.T) {
		cacheEnabled := common.MemoryCacheEnabled
		common.MemoryCacheEnabled = true
		t.Cleanup(func() {
			common.MemoryCacheEnabled = cacheEnabled
			baseCannotPay.Clear()
		})
		const channelID = 964_001
		model.CacheUpdateChannel(&model.Channel{Id: channelID, Key: "pst-pick-free-a\npst-pick-free-b", Status: common.ChannelStatusEnabled,
			ChannelInfo: model.ChannelInfo{IsMultiKey: true, MultiKeySize: 2, MultiKeyMode: constant.MultiKeyModePolling}})
		// NovelAI refused b a request of about 27 Anlas.
		noteBaseRefusal("pst-pick-free-b", 27, false)
		generation := func(parameters string) string {
			return `{"input":"1girl","model":"nai-diffusion-4-5-full","action":"generate","parameters":{` + parameters + `}}`
		}
		for _, tc := range []struct {
			name, body string
			on         bool
			chosen     string
		}{
			{"dearer than the refused one, about 62 Anlas", generation(`"width":1536,"height":1536,"steps":40`), true, "pst-pick-free-a"},
			{"as dear as the refused one", generation(`"width":832,"height":1216,"steps":40`), true, "pst-pick-free-a"},
			{"cheaper: free on Opus", generation(`"width":832,"height":1216,"steps":28`), true, "pst-pick-free-b"},
			{"a body that gives no price is priced as V5 (30 Anlas)", `{"input":"1girl","parameters":[]}`, true, "pst-pick-free-a"},
			{"the free fallback off", generation(`"width":1536,"height":1536,"steps":40`), false, "pst-pick-free-a"},
		} {
			// The distributor picked b, as idle as a.
			info := &relaycommon.RelayInfo{RelayMode: relayconstant.RelayModeNovelAIGenerateImage, ChannelMeta: &relaycommon.ChannelMeta{
				ChannelId: channelID, ChannelType: constant.ChannelTypeNovelAI, ChannelBaseUrl: "https://image.novelai.net", ChannelIsMultiKey: true,
				ChannelMultiKeyIndex: 1, ApiKey: "pst-pick-free-b", ChannelOtherSettings: dto.ChannelOtherSettings{NovelAIFreeFallback: tc.on},
			}}
			call := readCall([]byte(tc.body))
			candidates, skipped := (&Adaptor{call: &call}).keysToTry(channelKeyChoice(info), nil, true)
			release, apiErr := holdGeneration(queuedRequest(context.Background()), info, candidates, time.Now().Add(generationMaxWait))
			require.Nil(t, apiErr)
			assert.Equal(t, tc.chosen, info.ApiKey, tc.name)
			assert.Equal(t, tc.chosen == "pst-pick-free-a", len(skipped) == 1, tc.name)
			release()
		}
	})

	// The keys a request offers are ranked from what is stored only: a key
	// whose standing read makes the call free first, then a key not read, and
	// a key on which it costs Anlas last. A call outside the free limits costs
	// Anlas everywhere: the distributor's pick.
	t.Run("a multi-key channel prefers the keys whose standing read makes the call free", func(t *testing.T) {
		cacheEnabled := common.MemoryCacheEnabled
		common.MemoryCacheEnabled = true
		t.Cleanup(func() {
			common.MemoryCacheEnabled = cacheEnabled
			accounts.Clear()
		})
		const channelID = 964_002
		keys := []string{"pst-pick-rank-a", "pst-pick-rank-b", "pst-pick-rank-c"}
		model.CacheUpdateChannel(&model.Channel{Id: channelID, Key: strings.Join(keys, "\n"), Status: common.ChannelStatusEnabled,
			ChannelInfo: model.ChannelInfo{IsMultiKey: true, MultiKeySize: 3, MultiKeyMode: constant.MultiKeyModePolling}})
		anlas := int64(500)
		stored := func(key string, usage SubscriptionUsage) {
			accounts.Store(sha256.Sum256([]byte(key)), accountRead{subscription: &Subscription{Tier: opusTier, Active: true, Anlas: &anlas, Usage: &usage}, until: time.Now().Add(time.Minute)})
		}
		// a: Opus with its V5 allowance used up; b: never read; c: Opus with
		// 40% of the allowance left.
		stored(keys[0], SubscriptionUsage{Negative: true})
		stored(keys[2], SubscriptionUsage{Percent: 40})
		generation := func(model, parameters string) string {
			return `{"input":"1girl","model":"` + model + `","action":"generate","parameters":{` + parameters + `}}`
		}
		for _, tc := range []struct {
			name, body string
			full       string
			chosen     string
		}{
			{"V5 within the free limits: the free key", generation("nai-diffusion-5-full", `"width":1024,"height":1024,"steps":28`), "", keys[2]},
			{"the free key's line full: the key not read", generation("nai-diffusion-5-full", `"width":1024,"height":1024,"steps":28`), keys[2], keys[1]},
			{"V4.5 is free on both read keys: the pick", generation("nai-diffusion-4-5-full", `"width":1024,"height":1024`), "", keys[0]},
			{"outside the free limits: the pick", generation("nai-diffusion-5-full", `"width":1536,"height":1536`), "", keys[0]},
		} {
			var giveUp func()
			if tc.full != "" {
				giveUp = occupy(t, tc.full, 1)
			}
			info := &relaycommon.RelayInfo{RelayMode: relayconstant.RelayModeNovelAIGenerateImage, ChannelMeta: &relaycommon.ChannelMeta{
				ChannelId: channelID, ChannelType: constant.ChannelTypeNovelAI, ChannelBaseUrl: "https://image.novelai.net", ChannelIsMultiKey: true,
				ChannelMultiKeyIndex: 0, ApiKey: keys[0], ChannelOtherSettings: dto.ChannelOtherSettings{NovelAIQueueLimit: common.GetPointer(1)},
			}}
			call := readCall([]byte(tc.body))
			candidates, skipped := (&Adaptor{call: &call}).keysToTry(channelKeyChoice(info), nil, true)
			require.Empty(t, skipped, tc.name)
			release, apiErr := holdGeneration(queuedRequest(context.Background()), info, candidates, time.Now().Add(generationMaxWait))
			require.Nil(t, apiErr, tc.name)
			assert.Equal(t, tc.chosen, info.ApiKey, tc.name)
			release()
			if giveUp != nil {
				giveUp()
			}
		}
	})
}

// Requests arriving at once see each other's choice: with two keys and a
// limit of 10, exactly two take a key, ten wait for each, and the other 18
// fail, and every waiter gets its key exactly once.
func TestGenerationQueueUnderConcurrentArrivals(t *testing.T) {
	resetGenerationQueue(t)
	keys := []generationKey{{index: 0, key: "pst-arrivals-a"}, {index: 1, key: "pst-arrivals-b"}}
	start := make(chan struct{})
	tickets := make(chan *generationTicket, 40)
	var rejected atomic.Int32
	var arrivals sync.WaitGroup
	for range 40 {
		arrivals.Go(func() {
			<-start
			ticket, err := enterGenerationLine(keys, nil, -1, constant.MultiKeyModeRandom, 10)
			if err != nil {
				assert.ErrorIs(t, err, errGenerationQueueFull)
				rejected.Add(1)
				return
			}
			tickets <- ticket
		})
	}
	close(start)
	arrivals.Wait()
	close(tickets)

	holders, waiting := 0, map[string]int{}
	var served sync.WaitGroup
	var granted atomic.Int32
	for ticket := range tickets {
		if ticket.waiter == nil {
			holders++
		} else {
			waiting[ticket.key.key]++
		}
		served.Go(func() {
			release, err := ticket.wait(context.Background(), time.Now().Add(generationMaxWait))
			assert.NoError(t, err)
			granted.Add(1)
			release()
		})
	}
	assert.Equal(t, 2, holders)
	assert.Equal(t, map[string]int{"pst-arrivals-a": 10, "pst-arrivals-b": 10}, waiting)
	assert.Equal(t, int32(18), rejected.Load())
	done := make(chan struct{})
	go func() {
		served.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		require.FailNow(t, "a waiter never got its key")
	}
	assert.Equal(t, int32(22), granted.Load())
}

// A NovelAI channel on NovelAI's image host holds its key from the send
// until NovelAI's answer ended or the response body closes, on the native
// routes as on the converted ones: with no waiting allowed a second
// generation meanwhile gets the retryable 429, and with room in the line it
// reaches NovelAI only once the first answer ended. NovelAI's refusals of a
// key mark it, a success clears the mark, and other answers leave it. The
// fake proxy plays NovelAI's host, which the test cannot reach; it answers
// the first generation until finish closes.
func TestAdaptorSerializesGenerationsOnNovelAIsHost(t *testing.T) {
	resetGenerationQueue(t)
	service.InitHttpClient()
	var requests atomic.Int32
	finish := make(chan struct{})
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		assert.Equal(t, "http://image.novelai.net/ai/generate-image", r.URL.String())
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write([]byte("PK\x03\x04"))
		w.(http.Flusher).Flush()
		select {
		case <-finish:
		case <-r.Context().Done():
		}
	}))
	defer proxy.Close()
	send := func(limit int) (*http.Response, error) {
		info := &relaycommon.RelayInfo{RelayMode: relayconstant.RelayModeNovelAIGenerateImage, ChannelMeta: &relaycommon.ChannelMeta{
			ChannelType: constant.ChannelTypeNovelAI, ChannelBaseUrl: "http://image.novelai.net", ApiKey: "pst-serialized",
			ChannelSetting:       dto.ChannelSettings{Proxy: proxy.URL},
			ChannelOtherSettings: dto.ChannelOtherSettings{NovelAIQueueLimit: &limit},
		}}
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/ai/generate-image", strings.NewReader("{}"))
		resp, err := (&Adaptor{}).DoRequest(c, info, strings.NewReader(`{"input":"a cat"}`))
		if err != nil {
			return nil, err
		}
		return resp.(*http.Response), nil
	}

	first, err := send(0)
	require.NoError(t, err)
	_, err = send(0)
	var apiErr *types.NewAPIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusTooManyRequests, apiErr.StatusCode)
	assert.Equal(t, types.ErrorCodeNovelAIKeyBusy, apiErr.GetErrorCode())
	assert.Equal(t, int32(1), requests.Load(), "the second generation never reached NovelAI")

	require.NoError(t, first.Body.Close())
	second, err := send(0)
	require.NoError(t, err, "a closed response frees the key")
	_, err = send(0)
	require.ErrorAs(t, err, &apiErr, "the second generation holds the key while NovelAI answers it")

	type sent struct {
		resp *http.Response
		err  error
	}
	waited := make(chan sent)
	go func() {
		resp, err := send(1)
		waited <- sent{resp, err}
	}()
	require.Eventually(t, func() bool { return waitingFor("pst-serialized") == 1 }, 5*time.Second, time.Millisecond)
	assert.Equal(t, int32(2), requests.Load(), "a waiting generation has not reached NovelAI")
	close(finish)
	var third sent
	select {
	case third = <-waited:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "an ended answer did not free the key")
	}
	require.NoError(t, third.err, "an ended answer frees the key, though nothing read it")
	require.NoError(t, second.Body.Close())
	require.NoError(t, third.resp.Body.Close())
	assert.Equal(t, int32(3), requests.Load())

	t.Run("NovelAI's answers mark and clear a refused key", func(t *testing.T) {
		statuses := make(chan int, 4)
		refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(<-statuses)
			_, _ = w.Write([]byte(`{}`))
		}))
		t.Cleanup(refusing.Close)
		id := sha256.Sum256([]byte("pst-refused"))
		marked := func() bool {
			generationLinesMu.Lock()
			defer generationLinesMu.Unlock()
			_, refused := generationRefused[id]
			return refused
		}
		for _, answer := range []struct {
			status int
			marked bool
		}{{http.StatusPaymentRequired, true}, {http.StatusCreated, false}, {http.StatusPaymentRequired, true}, {http.StatusInternalServerError, true}} {
			statuses <- answer.status
			info := &relaycommon.RelayInfo{RelayMode: relayconstant.RelayModeNovelAIGenerateImage, ChannelMeta: &relaycommon.ChannelMeta{
				ChannelType: constant.ChannelTypeNovelAI, ChannelBaseUrl: "http://image.novelai.net", ApiKey: "pst-refused",
				ChannelSetting: dto.ChannelSettings{Proxy: refusing.URL},
			}}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/ai/generate-image", strings.NewReader("{}"))
			resp, err := (&Adaptor{}).DoRequest(c, info, strings.NewReader(`{"input":"a cat"}`))
			assert.Equal(t, answer.marked, marked(), "after %d", answer.status)
			if answer.status == http.StatusPaymentRequired {
				// A 402 is the relay's own error, never NovelAI's answer.
				var apiErr *types.NewAPIError
				require.ErrorAs(t, err, &apiErr)
				assert.Equal(t, http.StatusServiceUnavailable, apiErr.StatusCode)
				assert.Nil(t, resp)
				continue
			}
			require.NoError(t, err)
			assert.Equal(t, answer.status, resp.(*http.Response).StatusCode)
			require.NoError(t, resp.(*http.Response).Body.Close())
		}
	})
}

// stalledClient is a client that never reads: every write blocks until
// unblock is closed, and the first one closes entered.
type stalledClient struct {
	gin.ResponseWriter
	entered, unblock chan struct{}
	once             sync.Once
}

func (w *stalledClient) Write(data []byte) (int, error) {
	w.once.Do(func() { close(w.entered) })
	<-w.unblock
	return w.ResponseWriter.Write(data)
}

func (w *stalledClient) WriteString(data string) (int, error) {
	return w.Write([]byte(data))
}

// endTracker records that NovelAI's answer was read to its end.
type endTracker struct {
	io.Reader
	ended atomic.Bool
}

func (r *endTracker) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err == io.EOF {
		r.ended.Store(true)
	}
	return n, err
}

// NovelAI is free for the key's next generation once its answer has
// arrived, whatever the relay still has to write to its client: on every
// converted and native route, a client that never reads holds no slot once
// NovelAI's answer, larger than the relay's own buffers, ended. What waits
// for the relay is bounded: past generationReadAhead, NovelAI's answer is
// read no further until the relay takes some, and closing the body ends a
// read that waits on NovelAI. An error answer is read as it comes back, at
// most 1 MiB, and closed even when it breaks off, so the retry of the
// request on the same key does not wait for its own slot.
func TestGenerationSlotFreesOnceNovelAIAnswered(t *testing.T) {
	resetGenerationQueue(t)
	service.InitHttpClient()
	// A PNG of noise: about 1 MiB, which no compression shrinks.
	large := testImage(512, 512, func(x, y int) color.Color {
		v := crc32.ChecksumIEEE([]byte{byte(x), byte(x >> 8), byte(y), byte(y >> 8)})
		return color.NRGBA{R: uint8(v), G: uint8(v >> 8), B: uint8(v >> 16), A: 255}
	})
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	entry, err := writer.Create("image_0.png")
	require.NoError(t, err)
	_, err = entry.Write(large)
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	zipped := archive.String()
	// A step's preview each, then the final.
	var steps []map[string]any
	for step := range 28 {
		steps = append(steps, map[string]any{"event_type": "intermediate", "samp_ix": 0, "step_ix": step, "image": base64.StdEncoding.EncodeToString(testImage(8, 8, solid(color.Gray{Y: uint8(step)})))})
	}
	events := sseEvents(t, append(steps, map[string]any{"event_type": "final", "samp_ix": 0, "image": base64.StdEncoding.EncodeToString(large)})...)

	for _, tc := range []struct {
		mode              string
		relayMode         int
		model             string
		stream            bool
		body, contentType string
	}{
		{"chat", relayconstant.RelayModeChatCompletions, "nai-diffusion-4-5-full", false, zipped, "application/zip"},
		{"chat stream", relayconstant.RelayModeChatCompletions, "nai-diffusion-4-5-full", true, zipped, "application/zip"},
		{"images", relayconstant.RelayModeImagesGenerations, "nai-diffusion-4-5-full", false, zipped, "application/zip"},
		{"images stream", relayconstant.RelayModeImagesGenerations, "nai-diffusion-4-5-full", true, events, "text/event-stream"},
		{"V3 images stream", relayconstant.RelayModeImagesGenerations, "nai-diffusion-3", true, zipped, "application/zip"},
		{"native image", relayconstant.RelayModeNovelAIGenerateImage, "nai-diffusion-4-5-full", false, zipped, "application/zip"},
		{"native image stream", relayconstant.RelayModeNovelAIGenerateImageStream, "nai-diffusion-4-5-full", true, events, "text/event-stream"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			c, _, resp, info := imageStreamContext(t, tc.body, tc.contentType, 1)
			info.RelayMode, info.IsStream = tc.relayMode, tc.stream
			info.ChannelMeta = &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeNovelAI, ChannelBaseUrl: "https://image.novelai.net", ApiKey: "pst-stalled-" + tc.mode, UpstreamModelName: tc.model}
			release, apiErr := hold(c, info)
			require.Nil(t, apiErr)
			upstream := &endTracker{Reader: strings.NewReader(tc.body)}
			resp.Body = newGenerationBody(io.NopCloser(upstream), release)
			client := &stalledClient{ResponseWriter: c.Writer, entered: make(chan struct{}), unblock: make(chan struct{})}
			c.Writer = client
			generation, apiErr := BuildGeneration(nil, GenerationIntent{Model: tc.model, Prompt: "a cat", N: 1, Extras: map[string]json.RawMessage{"steps": raw("28")}})
			require.Nil(t, apiErr)
			adaptor := &Adaptor{generation: generation, output: ImageOutput{ResponseFormat: "b64_json", OutputFormat: formatPNG, Background: "opaque", Quality: "auto", PartialImages: 1, Event: "image_generation"}}
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _ = adaptor.DoResponse(c, resp, info)
			}()
			defer func() {
				close(client.unblock)
				<-done
			}()
			select {
			case <-client.entered:
			case <-time.After(5 * time.Second):
				t.Fatal("the relay never wrote to its client")
			}

			assert.Eventually(t, func() bool { return keyIsFree(info.ApiKey) }, 5*time.Second, time.Millisecond, "the key is free while the client has read nothing")
			assert.True(t, upstream.ended.Load(), "NovelAI's answer was read to its end")
		})
	}

	t.Run("what waits for the relay is bounded", func(t *testing.T) {
		savedAhead := generationReadAhead
		generationReadAhead = 64 << 10
		t.Cleanup(func() { generationReadAhead = savedAhead })
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/ai/generate-image", nil)
		info := officialKey("pst-read-ahead", common.GetPointer(0))
		release, apiErr := hold(c, info)
		require.Nil(t, apiErr)
		upstream := &endTracker{Reader: strings.NewReader(zipped)}
		body := newGenerationBody(io.NopCloser(upstream), release)
		defer body.Close()

		_, apiErr = hold(c, info)
		require.NotNil(t, apiErr, "NovelAI's answer is not read past the read-ahead while nothing takes it")
		assert.False(t, upstream.ended.Load())
		read, err := io.ReadAll(body)
		require.NoError(t, err)
		assert.Equal(t, zipped, string(read), "the answer arrives whole and in order")
		assert.Eventually(t, func() bool { return keyIsFree(info.ApiKey) }, 5*time.Second, time.Millisecond)

		// A read waiting on a NovelAI that sends nothing more ends when the
		// body closes (the idle timeout and the stream cleanup close it),
		// which frees the slot.
		release, apiErr = hold(c, info)
		require.Nil(t, apiErr)
		silent, _ := io.Pipe()
		waiting := newGenerationBody(silent, release)
		readErr := make(chan error)
		go func() {
			_, err := waiting.Read(make([]byte, 8))
			readErr <- err
		}()
		require.NoError(t, waiting.Close())
		assert.ErrorIs(t, <-readErr, errGenerationBodyClosed)
		assert.True(t, keyIsFree(info.ApiKey))
	})

	t.Run("an error answer that breaks off", func(t *testing.T) {
		var requests atomic.Int32
		ended := make(chan struct{})
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if requests.Add(1) > 1 {
				// More than the relay keeps, and no end before the test's.
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write(bytes.Repeat([]byte("x"), 3<<20))
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
				case <-ended:
				}
				return
			}
			// A 500 that promises more than it sends.
			w.Header().Set("Content-Length", "1000")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"statusCode":500,"message":"Error gen`))
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				_ = conn.Close()
			}
		}))
		t.Cleanup(proxy.Close)
		t.Cleanup(func() { close(ended) })
		// No waiting: a key the failed attempt kept would fail the retry
		// with a 429 at once.
		info := &relaycommon.RelayInfo{RelayMode: relayconstant.RelayModeImagesGenerations, ChannelMeta: &relaycommon.ChannelMeta{
			ChannelType: constant.ChannelTypeNovelAI, ChannelBaseUrl: "http://image.novelai.net", ApiKey: "pst-error-answer",
			ChannelSetting:       dto.ChannelSettings{Proxy: proxy.URL},
			ChannelOtherSettings: dto.ChannelOtherSettings{NovelAIQueueLimit: common.GetPointer(0)},
		}}
		generation, apiErr := BuildGeneration(nil, GenerationIntent{Model: "nai-diffusion-4-5-full", Prompt: "a cat", N: 1})
		require.Nil(t, apiErr)
		adaptor := &Adaptor{generation: generation}
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", nil)

		resp, err := adaptor.DoRequest(c, info, strings.NewReader(`{}`))
		require.NoError(t, err)
		// What the image relay does with an error answer.
		relayErr := service.RelayErrorHandler(c.Request.Context(), resp.(*http.Response), false)
		assert.Equal(t, http.StatusInternalServerError, relayErr.StatusCode)
		assert.False(t, types.IsSkipRetryError(relayErr), "a 500 is retried")

		// The retry, on the same key and client request.
		resp, err = adaptor.DoRequest(c, info, strings.NewReader(`{}`))
		require.NoError(t, err, "the failed attempt left the slot free")
		body, err := io.ReadAll(resp.(*http.Response).Body)
		require.NoError(t, err)
		assert.Len(t, body, 1<<20, "an error answer is kept up to 1 MiB")
		assert.True(t, keyIsFree(info.ApiKey), "the rest of the answer was not waited for: closing it freed the key")
		assert.Equal(t, int32(2), requests.Load())
	})
}

// sseEvents is NovelAI's /ai/generate-image-stream answer in SSE mode.
func sseEvents(t *testing.T, events ...map[string]any) string {
	t.Helper()
	var body strings.Builder
	for _, event := range events {
		fmt.Fprintf(&body, "event: %s\ndata: %s\n\n", event["event_type"], mustMarshal(t, event))
	}
	return body.String()
}

// streamedEvent is one event an OpenAI image stream client received.
type streamedEvent struct {
	name string
	data map[string]any
}

// streamedEvents splits an SSE response into its events; a data-only event
// (an error chunk, [DONE]) has no name.
func streamedEvents(t *testing.T, body string) []streamedEvent {
	t.Helper()
	var events []streamedEvent
	for block := range strings.SplitSeq(body, "\n\n") {
		var event streamedEvent
		for line := range strings.SplitSeq(block, "\n") {
			if name, ok := strings.CutPrefix(line, "event: "); ok {
				event.name = name
			}
			if data, ok := strings.CutPrefix(line, "data: "); ok {
				if data == "[DONE]" {
					event.data = map[string]any{"[DONE]": true}
					continue
				}
				require.NoError(t, common.UnmarshalJsonStr(data, &event.data), data)
			}
		}
		if event.data != nil {
			events = append(events, event)
		}
	}
	return events
}

// imageStreamContext is a stream: true images request whose NovelAI answer
// is body, reserved at count images per call.
func imageStreamContext(t *testing.T, body, contentType string, count int) (*gin.Context, *httptest.ResponseRecorder, *http.Response, *relaycommon.RelayInfo) {
	t.Helper()
	savedTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = savedTimeout })
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", nil)
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{contentType}}, Body: io.NopCloser(strings.NewReader(body))}
	info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{}, IsStream: true, RelayFormat: types.RelayFormatOpenAIImage}
	info.PriceData.UsePrice = true
	info.PriceData.AddOtherRatio("n", float64(count))
	return c, recorder, resp, info
}

// cancelAfterWriter is a client that leaves once it received needle.
type cancelAfterWriter struct {
	gin.ResponseWriter
	needle string
	cancel context.CancelFunc
}

func (w *cancelAfterWriter) Write(data []byte) (int, error) {
	n, err := w.ResponseWriter.Write(data)
	if strings.Contains(string(data), w.needle) {
		w.cancel()
	}
	return n, err
}

func (w *cancelAfterWriter) WriteString(data string) (int, error) {
	return w.Write([]byte(data))
}

// leavingWriter is a client whose connection broke on the first write: the
// write fails, and the server ends the request.
type leavingWriter struct {
	gin.ResponseWriter
	cancel context.CancelFunc
}

func (w *leavingWriter) Write([]byte) (int, error) {
	w.cancel()
	return 0, errors.New("broken pipe")
}

func (w *leavingWriter) WriteString(data string) (int, error) {
	return w.Write([]byte(data))
}

// clientLeavingReader is a NovelAI answer whose read the client's leaving
// ends: it cancels the request and fails as the upstream read then does.
type clientLeavingReader struct {
	cancel context.CancelFunc
}

func (r clientLeavingReader) Read([]byte) (int, error) {
	r.cancel()
	return 0, context.Canceled
}

// failingWriter is a client whose connection broke.
type failingWriter struct {
	gin.ResponseWriter
	attempts int
}

func (w *failingWriter) Write([]byte) (int, error) {
	w.attempts++
	return 0, errors.New("broken pipe")
}

func (w *failingWriter) WriteString(data string) (int, error) {
	return w.Write([]byte(data))
}

// An images stream relays NovelAI's SSE as OpenAI's events: at most
// partial_images previews of sample 0, evenly spaced over the steps (here 4
// steps and 2 partials: after steps 2 and 3), reported with their own format
// and size; one completed event per final in sample order whatever order
// NovelAI finished them in, with the seed of each image and the usage on the
// last only; no [DONE]. The billed count becomes the completed events once
// NovelAI ended the stream: an error event after 200, a duplicate final or a
// stream that ends early bills the images delivered (those after a missing
// one included) and ends with OpenAI's error event, without [DONE]; an
// error before any image fails the request, which bills nothing; a client
// that leaves keeps the reservation. V3, which cannot stream, answers whole and gets completed
// events only, named for edits on /v1/images/edits.
func TestImagesStreamRelaysNovelAIEvents(t *testing.T) {
	require.NoError(t, i18n.Init())
	red := testImage(16, 16, solid(color.NRGBA{R: 255, A: 255}))
	blue := testImage(16, 16, solid(color.NRGBA{B: 255, A: 255}))
	encode := base64.StdEncoding.EncodeToString
	// preview is a JPEG whose size names its sample and step: (8 + sample)
	// x (step + 1).
	preview := func(sample, step int) string {
		var buffer bytes.Buffer
		require.NoError(t, jpeg.Encode(&buffer, image.NewRGBA(image.Rect(0, 0, 8+sample, step+1)), nil))
		return encode(buffer.Bytes())
	}
	intermediate := func(sample, step int) map[string]any {
		return map[string]any{"event_type": "intermediate", "samp_ix": sample, "step_ix": step, "gen_id": 7, "sigma": 1.5, "image": preview(sample, step)}
	}
	final := func(sample int, data []byte) map[string]any {
		return map[string]any{"event_type": "final", "samp_ix": sample, "gen_id": 7, "image": encode(data)}
	}
	failure := map[string]any{"event_type": "error", "code": 500, "message": "Error generating image, an internal error occurred"}
	generation, apiErr := BuildGeneration(nil, GenerationIntent{Model: "nai-diffusion-4-5-full", Prompt: "a cat", N: 2, Extras: map[string]json.RawMessage{"steps": raw("4"), "seed": raw("100")}})
	require.Nil(t, apiErr)
	output := ImageOutput{OutputFormat: formatPNG, Background: "opaque", PartialImages: 2, Quality: "auto", Event: "image_generation"}
	tokens := generation.Tokens
	require.Equal(t, 1290, tokens.PerImage, "a 1024x1024 image")
	require.Zero(t, tokens.InputImages)
	// completed checks a completed event; the last one carries the usage of
	// the delivered images delivered with it, the others zeros.
	completed := func(t *testing.T, event streamedEvent, want []byte, seed float64, delivered int) {
		t.Helper()
		assert.Equal(t, "image_generation.completed", event.name)
		assert.Equal(t, event.name, event.data["type"])
		got, err := base64.StdEncoding.DecodeString(event.data["b64_json"].(string))
		require.NoError(t, err)
		assert.Equal(t, want, got)
		assert.Equal(t, seed, event.data["seed"])
		assert.Equal(t, "png", event.data["output_format"])
		assert.Equal(t, "1024x1024", event.data["size"])
		assert.Equal(t, "auto", event.data["quality"])
		assert.Equal(t, "opaque", event.data["background"])
		usage := event.data["usage"].(map[string]any)
		if delivered == 0 {
			assert.Equal(t, map[string]any{"input_tokens": 0.0, "input_tokens_details": map[string]any{"text_tokens": 0.0, "image_tokens": 0.0}, "output_tokens": 0.0, "total_tokens": 0.0}, usage, "the usage counts once, on the last image")
			return
		}
		assert.Equal(t, map[string]any{
			"input_tokens":         float64(tokens.Text),
			"input_tokens_details": map[string]any{"text_tokens": float64(tokens.Text), "image_tokens": 0.0},
			"output_tokens":        float64(delivered * 1290),
			"total_tokens":         float64(tokens.Text + delivered*1290),
		}, usage)
	}
	// errorEvent checks that a stream ends as OpenAI's image streams do on a
	// failure: an error event, typed, and no [DONE].
	errorEvent := func(t *testing.T, events []streamedEvent, message string) {
		t.Helper()
		require.NotEmpty(t, events)
		event := events[len(events)-1]
		assert.Equal(t, "error", event.name)
		assert.Equal(t, "error", event.data["type"])
		require.Contains(t, event.data, "error")
		assert.Contains(t, event.data["error"].(map[string]any)["message"], message)
	}

	t.Run("partials from sample 0, completed in sample order", func(t *testing.T) {
		body := sseEvents(t, intermediate(0, 0), intermediate(1, 0), intermediate(0, 1), intermediate(1, 1), intermediate(1, 2), intermediate(0, 2), intermediate(0, 3), final(1, blue), final(0, red))
		c, recorder, resp, info := imageStreamContext(t, body, "text/event-stream", 2)

		usage, apiErr := imagesStreamResponse(c, resp, info, generation, output, nil)

		require.Nil(t, apiErr)
		assert.Equal(t, tokens.Usage(2), usage)
		assert.Equal(t, 2*1290, usage.CompletionTokens)
		assert.Equal(t, "text/event-stream", recorder.Header().Get("Content-Type"))
		events := streamedEvents(t, recorder.Body.String())
		require.Len(t, events, 4, recorder.Body.String())
		for i, event := range events[:2] {
			assert.Equal(t, "image_generation.partial_image", event.name)
			assert.Equal(t, float64(i), event.data["partial_image_index"])
			assert.Equal(t, preview(0, i+1), event.data["b64_json"], "sample 0 after steps 2 and 3")
			assert.Equal(t, "jpeg", event.data["output_format"], "the preview's own format")
			assert.Equal(t, fmt.Sprintf("8x%d", i+2), event.data["size"], "the preview's own size")
		}
		completed(t, events[2], red, 100, 0)
		completed(t, events[3], blue, 101, 2)
		assert.NotContains(t, recorder.Body.String(), "[DONE]", "OpenAI image streams send no [DONE]")
		assert.Equal(t, 2.0, info.PriceData.OtherRatios()["n"])
		assert.Contains(t, []relaycommon.StreamEndReason{relaycommon.StreamEndReasonDone, relaycommon.StreamEndReasonEOF}, info.StreamStatus.EndReason)
		assert.False(t, info.StreamStatus.ResponseFailed())
	})

	// The stream of a forwarder that labels it otherwise is still read as one.
	t.Run("no partials unless asked", func(t *testing.T) {
		body := sseEvents(t, intermediate(0, 0), intermediate(0, 1), intermediate(0, 2), final(0, red), final(1, blue))
		c, recorder, resp, info := imageStreamContext(t, body, "application/octet-stream", 2)
		withoutPartials := output
		withoutPartials.PartialImages = 0

		_, apiErr := imagesStreamResponse(c, resp, info, generation, withoutPartials, nil)

		require.Nil(t, apiErr)
		events := streamedEvents(t, recorder.Body.String())
		require.Len(t, events, 2)
		completed(t, events[0], red, 100, 0)
		completed(t, events[1], blue, 101, 2)
	})

	// An image sent in order before the failure went out as not the last,
	// without the usage; one held back for a missing sample goes out last,
	// with it.
	for _, tc := range []struct {
		name      string
		events    []map[string]any
		want      [][]byte
		seeds     []float64
		withUsage bool
		message   string
	}{
		{"an error event after 200 bills the images delivered", []map[string]any{final(0, red), failure}, [][]byte{red}, []float64{100}, false, "Error generating image, an internal error occurred"},
		{"a stream that ends early bills the images that arrived", []map[string]any{intermediate(0, 0), final(1, blue)}, [][]byte{blue}, []float64{101}, true, "ended after 1 of 2 images"},
		{"a duplicate final breaks the stream", []map[string]any{final(0, red), final(0, blue)}, [][]byte{red}, []float64{100}, false, "already finished"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, recorder, resp, info := imageStreamContext(t, sseEvents(t, tc.events...), "text/event-stream", 2)

			usage, apiErr := imagesStreamResponse(c, resp, info, generation, output, nil)

			require.Nil(t, apiErr)
			assert.Equal(t, tokens.Usage(len(tc.want)), usage, "the images delivered, not the 2 asked for")
			events := streamedEvents(t, recorder.Body.String())
			require.Len(t, events, len(tc.want)+1, recorder.Body.String())
			for i, want := range tc.want {
				delivered := 0
				if tc.withUsage && i == len(tc.want)-1 {
					delivered = len(tc.want)
				}
				completed(t, events[i], want, tc.seeds[i], delivered)
			}
			errorEvent(t, events, tc.message)
			assert.Equal(t, float64(len(tc.want)), info.PriceData.OtherRatios()["n"])
			assert.True(t, info.StreamStatus.ResponseFailed())
		})
	}

	// The images held back for a missing sample reach the client in sample
	// order when the stream ends, and only the last of them carries the
	// usage, so a client that adds up the events counts it once.
	t.Run("images held back for a missing sample carry the usage on the last", func(t *testing.T) {
		three, apiErr := BuildGeneration(nil, GenerationIntent{Model: "nai-diffusion-4-5-full", Prompt: "a cat", N: 3, Extras: map[string]json.RawMessage{"steps": raw("4"), "seed": raw("100")}})
		require.Nil(t, apiErr)
		require.Equal(t, tokens, three.Tokens)
		c, recorder, resp, info := imageStreamContext(t, sseEvents(t, final(2, blue), final(1, red)), "text/event-stream", 3)

		usage, apiErr := imagesStreamResponse(c, resp, info, three, output, nil)

		require.Nil(t, apiErr)
		assert.Equal(t, tokens.Usage(2), usage, "the images delivered, not the 3 asked for")
		events := streamedEvents(t, recorder.Body.String())
		require.Len(t, events, 3, recorder.Body.String())
		completed(t, events[0], red, 101, 0)
		completed(t, events[1], blue, 102, 2)
		errorEvent(t, events, "ended after 2 of 3 images")
		assert.Equal(t, 2.0, info.PriceData.OtherRatios()["n"])
	})

	t.Run("an error before any image fails the request", func(t *testing.T) {
		c, recorder, resp, info := imageStreamContext(t, sseEvents(t, intermediate(0, 0), failure), "text/event-stream", 2)

		usage, apiErr := imagesStreamResponse(c, resp, info, generation, output, nil)

		require.NotNil(t, apiErr)
		assert.Nil(t, usage)
		assert.Equal(t, http.StatusBadGateway, apiErr.StatusCode)
		assert.True(t, types.IsSkipRetryError(apiErr), "NovelAI accepted the job")
		assert.Contains(t, apiErr.Error(), "Error generating image, an internal error occurred")
		assert.NotContains(t, recorder.Body.String(), "completed")
	})

	t.Run("a client that leaves keeps the reservation", func(t *testing.T) {
		c, _, resp, info := imageStreamContext(t, sseEvents(t, final(0, red), final(1, blue)), "text/event-stream", 2)
		ctx, cancel := context.WithCancel(c.Request.Context())
		t.Cleanup(cancel)
		c.Request = c.Request.WithContext(ctx)
		c.Writer = &cancelAfterWriter{ResponseWriter: c.Writer, needle: "completed", cancel: cancel}

		usage, apiErr := imagesStreamResponse(c, resp, info, generation, output, nil)

		require.Nil(t, apiErr)
		assert.Equal(t, tokens.Usage(2), usage, "the reserved images")
		assert.Equal(t, 2.0, info.PriceData.OtherRatios()["n"], "a client abort never lowers the charge")
	})

	// NovelAI may still generate what a broken stream (a transport error, a
	// timeout) was charged for: the reservation stays, and the client learns
	// the stream was cut.
	t.Run("a broken stream keeps the reservation", func(t *testing.T) {
		c, recorder, resp, info := imageStreamContext(t, "", "text/event-stream", 2)
		resp.Body = io.NopCloser(io.MultiReader(strings.NewReader(sseEvents(t, final(0, red))), iotest.ErrReader(errors.New("connection reset by peer"))))

		usage, apiErr := imagesStreamResponse(c, resp, info, generation, output, nil)

		require.Nil(t, apiErr)
		assert.Equal(t, tokens.Usage(2), usage, "the reserved images")
		events := streamedEvents(t, recorder.Body.String())
		require.Len(t, events, 2, recorder.Body.String())
		completed(t, events[0], red, 100, 0)
		errorEvent(t, events, "upstream stream ended before the response was complete")
		assert.Equal(t, 2.0, info.PriceData.OtherRatios()["n"])
		assert.Equal(t, relaycommon.StreamEndReasonScannerErr, info.StreamStatus.EndReason)
	})

	// A client whose connection broke is a client that left, even when
	// NovelAI's stream ended before the failed write, and nothing more is
	// written to it.
	for _, event := range []map[string]any{intermediate(0, 3), final(0, red)} {
		t.Run(fmt.Sprintf("a failed write of a %s event keeps the reservation", event["event_type"]), func(t *testing.T) {
			c, _, _, info := imageStreamContext(t, "", "text/event-stream", 2)
			writer := &failingWriter{ResponseWriter: c.Writer}
			c.Writer = writer
			info.StreamStatus = relaycommon.NewStreamStatus()
			stream := &imageStream{c: c, info: info, generation: generation, output: output,
				received: make([]bool, generation.NSamples), pending: map[int]renderedImage{}}

			stream.handle(string(mustMarshal(t, event)), &helper.StreamResult{})
			info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonEOF, nil)
			usage, apiErr := stream.finish()

			require.Nil(t, apiErr)
			assert.Equal(t, tokens.Usage(2), usage, "the reserved images")
			assert.Equal(t, 2.0, info.PriceData.OtherRatios()["n"], "a client abort never lowers the charge")
			assert.Equal(t, 1, writer.attempts, "one failed write, no retry")
			assert.Equal(t, relaycommon.StreamEndReasonClientGone, info.StreamStatus.EndReason)
			assert.Equal(t, perfmetrics.OutcomeIgnored, perfmetrics.ClassifyRelayOutcome(c.Request.Context(), info, apiErr))
		})
	}

	t.Run("V3 answers whole: completed events from the zip", func(t *testing.T) {
		v3, apiErr := BuildGeneration(nil, GenerationIntent{Model: "nai-diffusion-3", Prompt: "a cat", N: 3, Image: red, Extras: map[string]json.RawMessage{"seed": raw("100")}})
		require.Nil(t, apiErr)
		require.False(t, v3.Streamable)
		var archive bytes.Buffer
		writer := zip.NewWriter(&archive)
		for i, data := range [][]byte{red, blue} {
			entry, err := writer.Create(fmt.Sprintf("image_%d.png", i))
			require.NoError(t, err)
			_, err = entry.Write(data)
			require.NoError(t, err)
		}
		require.NoError(t, writer.Close())
		// NovelAI returned two of the three images reserved.
		c, recorder, resp, info := imageStreamContext(t, archive.String(), "application/zip", 3)
		edit := output
		edit.Event = "image_edit"

		usage, apiErr := imagesStreamResponse(c, resp, info, v3, edit, nil)

		require.Nil(t, apiErr)
		// The 16x16 source makes a 1024x1024 canvas: the source counts as
		// one input image, and the two images delivered as completion.
		assert.Equal(t, "1024x1024", v3.Size())
		assert.Equal(t, GenerationTokens{Text: v3.Tokens.Text, InputImages: 1290, PerImage: 1290}, v3.Tokens)
		assert.Equal(t, v3.Tokens.Usage(2), usage)
		events := streamedEvents(t, recorder.Body.String())
		require.Len(t, events, 2, recorder.Body.String())
		for i, event := range events {
			assert.Equal(t, "image_edit.completed", event.name)
			assert.Equal(t, v3.Size(), event.data["size"])
			assert.Equal(t, float64(100+i), event.data["seed"])
		}
		assert.Zero(t, events[0].data["usage"].(map[string]any)["input_tokens"])
		assert.Equal(t, map[string]any{
			"input_tokens":         float64(v3.Tokens.Text + 1290),
			"input_tokens_details": map[string]any{"text_tokens": float64(v3.Tokens.Text), "image_tokens": 1290.0},
			"output_tokens":        2 * 1290.0,
			"total_tokens":         float64(v3.Tokens.Text + 3*1290),
		}, events[1].data["usage"])
		assert.Equal(t, 2.0, info.PriceData.OtherRatios()["n"], "billed per image received")
		assert.Equal(t, relaycommon.StreamEndReasonDone, info.StreamStatus.EndReason)
		assert.True(t, info.PerformanceWholeOutput, "the images arrived whole: throughput spans the request")
	})
}

// A client that leaves a converted request keeps the reserved charge, its
// usage included, and is no perf-metrics health sample, as on the native
// routes and the relay streams: a write to it fails, or its leaving ends the
// read of NovelAI's answer. That holds when NovelAI made fewer images than
// reserved too.
func TestConvertedResponsesCountClientAbortsAsCancellations(t *testing.T) {
	require.NoError(t, i18n.Init())
	red := testImage(16, 16, solid(color.NRGBA{R: 255, A: 255}))
	archives := map[int][]byte{}
	for _, made := range []int{1, 2} {
		var archive bytes.Buffer
		writer := zip.NewWriter(&archive)
		for i := range made {
			entry, err := writer.Create(fmt.Sprintf("image_%d.png", i))
			require.NoError(t, err)
			_, err = entry.Write(red)
			require.NoError(t, err)
		}
		require.NoError(t, writer.Close())
		archives[made] = archive.Bytes()
	}

	for _, mode := range []string{"chat", "chat stream", "images", "V3 images stream"} {
		for _, leaves := range []string{"write fails", "read ends"} {
			for _, made := range []int{2, 1} {
				t.Run(fmt.Sprintf("%s, %s, %d of 2 made", mode, leaves, made), func(t *testing.T) {
					archive := archives[made]
					model, relayMode := "nai-diffusion-4-5-full", relayconstant.RelayModeImagesGenerations
					switch mode {
					case "chat", "chat stream":
						relayMode = relayconstant.RelayModeChatCompletions
					case "V3 images stream":
						model = "nai-diffusion-3"
					}
					c, _, resp, info := imageStreamContext(t, string(archive), "application/zip", 2)
					info.RelayMode, info.IsStream, info.UpstreamModelName = relayMode, strings.HasSuffix(mode, "stream"), model
					ctx, cancel := context.WithCancel(c.Request.Context())
					t.Cleanup(cancel)
					c.Request = c.Request.WithContext(ctx)
					switch leaves {
					case "write fails":
						c.Writer = &leavingWriter{ResponseWriter: c.Writer, cancel: cancel}
					case "read ends":
						resp.Body = io.NopCloser(io.MultiReader(bytes.NewReader(archive[:16]), clientLeavingReader{cancel: cancel}))
					}
					generation, apiErr := BuildGeneration(nil, GenerationIntent{Model: model, Prompt: "a cat", N: 2})
					require.Nil(t, apiErr)
					adaptor := &Adaptor{generation: generation, output: ImageOutput{ResponseFormat: "b64_json", OutputFormat: formatPNG, Background: "opaque", Quality: "auto", Event: "image_generation"}}

					usage, apiErr := adaptor.DoResponse(c, resp, info)

					require.Nil(t, apiErr)
					assert.Equal(t, generation.Tokens.Usage(2), usage, "the usage of the reserved images")
					assert.Equal(t, 2*generation.Tokens.PerImage, usage.(*dto.Usage).CompletionTokens)
					assert.Equal(t, 2.0, info.PriceData.OtherRatios()["n"], "a client abort never lowers the charge")
					assert.Equal(t, perfmetrics.OutcomeIgnored, perfmetrics.ClassifyRelayOutcome(c.Request.Context(), info, apiErr))
				})
			}
		}
	}
}

// chatContext is a chat completion whose raw body is body.
func chatContext(t *testing.T, body string) (*gin.Context, *httptest.ResponseRecorder, *dto.GeneralOpenAIRequest) {
	t.Helper()
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	request := &dto.GeneralOpenAIRequest{}
	require.NoError(t, common.UnmarshalBodyReusable(c, request))
	return c, recorder, request
}

// A chat completion generates from the text of the last user message only,
// its text parts joined by newlines; the system prompt and the history,
// which carries earlier images as base64, are left out. An image in that
// message makes it img2img; n is the number of images and size the canvas.
// NovelAI's extension keys come from the top level, extra_body or
// extra_fields, in that order, and their aliases count too.
func TestChatGenerationIntent(t *testing.T) {
	require.NoError(t, i18n.Init())
	source := testImage(32, 32, solid(color.NRGBA{G: 255, A: 255}))
	dataURL := DataURL(source, formatPNG)
	history := `{"role":"system","content":"You draw."},{"role":"user","content":"a dog"},{"role":"assistant","content":"![image](` + dataURL + `)"}`
	for _, tc := range []struct {
		name   string
		body   string
		prompt string
		image  bool
		n      int
		size   string
		extras map[string]string
	}{
		{"string content", `{"model":"nai-diffusion-4-5-full","messages":[` + history + `,{"role":"user","content":"1girl, smile"}]}`, "1girl, smile", false, 1, "", map[string]string{}},
		{"text parts and an image", `{"model":"nai-diffusion-4-5-full","messages":[` + history + `,{"role":"user","content":[{"type":"text","text":"1girl"},{"type":"image_url","image_url":{"url":"` + dataURL + `"}},{"type":"text","text":"smile"}]}]}`, "1girl\nsmile", true, 1, "", map[string]string{}},
		{"n, size, extension keys and extra_body", `{"model":"nai-diffusion-4-5-full","messages":[{"role":"user","content":"a cat"}],"n":2,"size":"832x1216","seed":7,"steps":10,"extra_body":{"steps":20,"negative_prompt":"bad hands"},"temperature":0.5}`, "a cat", false, 2, "832x1216", map[string]string{"seed": "7", "steps": "10", "negative_prompt": `"bad hands"`}},
		{"extra_fields after extra_body, and aliases", `{"model":"nai-diffusion-4-5-full","messages":[{"role":"user","content":"a cat"}],"extra_body":{"steps":20},"extra_fields":{"steps":10,"cfg_scale":6,"uc":"lowres","width":832}}`, "a cat", false, 1, "", map[string]string{"steps": "20", "scale": "6", "negative_prompt": `"lowres"`, "width": "832"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, request := chatContext(t, tc.body)

			intent, apiErr := chatGenerationIntent(c, &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{}}, request)

			require.Nil(t, apiErr)
			assert.Equal(t, "nai-diffusion-4-5-full", intent.Model)
			assert.Equal(t, tc.prompt, intent.Prompt)
			assert.Equal(t, tc.n, intent.N)
			assert.Equal(t, tc.size, intent.Size)
			assert.Equal(t, formatPNG, intent.ImageFormat)
			if tc.image {
				assert.Equal(t, source, intent.Image)
			} else {
				assert.Nil(t, intent.Image)
			}
			extras := map[string]string{}
			for key, value := range intent.Extras {
				extras[key] = string(value)
			}
			assert.Equal(t, tc.extras, extras)
		})
	}

	for _, tc := range []struct {
		name, body, message string
	}{
		{"no user message", `{"model":"nai-diffusion-4-5-full","messages":[{"role":"system","content":"a cat"}]}`, i18n.Translate("", i18n.MsgNovelAIChatPromptMissing)},
		{"two images", `{"model":"nai-diffusion-4-5-full","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"` + dataURL + `"}},{"type":"image_url","image_url":"` + dataURL + `"}]}]}`, "the request carries 2"},
		{"n above the image limit", `{"model":"nai-diffusion-4-5-full","messages":[{"role":"user","content":"a cat"}],"n":129}`, "n must be between 1 and 128"},
		{"a negative n", `{"model":"nai-diffusion-4-5-full","messages":[{"role":"user","content":"a cat"}],"n":-1}`, "n must be between 1 and 128"},
		{"an ambiguous key in extra_body", `{"model":"nai-diffusion-4-5-full","messages":[{"role":"user","content":"a cat"}],"extra_body":{"cfg":5}}`, "cfg is not supported"},
		{"an image that is not one", `{"model":"nai-diffusion-4-5-full","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,bm90IGFuIGltYWdl"}}]}]}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, request := chatContext(t, tc.body)

			intent, apiErr := chatGenerationIntent(c, &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{}}, request)
			if apiErr == nil {
				// An image is checked once the generation decodes it.
				_, apiErr = BuildGeneration(c, intent)
			}

			require.NotNil(t, apiErr)
			assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)
			assert.True(t, types.IsSkipRetryError(apiErr))
			assert.Contains(t, apiErr.Error(), tc.message)
		})
	}
}

// A chat completion answers with the images as Markdown PNG data URLs (a
// WebP NovelAI sent is transcoded: some chat clients drop other formats):
// without stream, one assistant message; with stream, a role chunk, one
// chunk per whole image, the stop chunk, the usage chunk unless the client
// turned it off, and [DONE]. The usage is the prompt estimate with no
// completion tokens, and the billed count the images sent. A 2xx without
// images is a final 502, which on a stream follows the role chunk.
func TestChatResponse(t *testing.T) {
	require.NoError(t, i18n.Init())
	red := testImage(16, 16, solid(color.NRGBA{R: 255, A: 255}))
	webp, err := base64.StdEncoding.DecodeString("UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA==")
	require.NoError(t, err)
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	for i, data := range [][]byte{red, webp} {
		entry, err := writer.Create(fmt.Sprintf("image_%d.png", i))
		require.NoError(t, err)
		_, err = entry.Write(data)
		require.NoError(t, err)
	}
	require.NoError(t, writer.Close())
	generation, apiErr := BuildGeneration(nil, GenerationIntent{Model: "nai-diffusion-4-5-full", Prompt: "a cat", N: 2})
	require.Nil(t, apiErr)
	// The 2 images delivered of the 3 reserved, at 1024x1024.
	prompt := generation.Tokens.Text
	delivered := &dto.Usage{PromptTokens: prompt, CompletionTokens: 2 * 1290, TotalTokens: prompt + 2*1290, PromptTokensDetails: dto.InputTokenDetails{TextTokens: prompt}}
	respond := func(t *testing.T, stream, includeUsage bool, body []byte) (*httptest.ResponseRecorder, *relaycommon.RelayInfo, *dto.Usage, *types.NewAPIError) {
		t.Helper()
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		c.Set(common.RequestIdKey, "req-1")
		info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "nai-diffusion-4-5-full"}, IsStream: stream, ShouldIncludeUsage: includeUsage}
		info.PriceData.UsePrice = true
		info.PriceData.AddOtherRatio("n", 3)
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/zip"}}, Body: io.NopCloser(bytes.NewReader(body))}
		usage, apiErr := chatResponse(c, resp, info, generation, nil)
		return recorder, info, usage, apiErr
	}
	// markdownPNGs reads the Markdown images of content back as PNGs.
	markdownPNGs := func(t *testing.T, content string) [][]byte {
		t.Helper()
		var images [][]byte
		for part := range strings.SplitSeq(content, "\n\n") {
			encoded, ok := strings.CutPrefix(part, "![image](data:image/png;base64,")
			require.True(t, ok, part[:min(len(part), 40)])
			encoded, ok = strings.CutSuffix(encoded, ")")
			require.True(t, ok)
			data, err := base64.StdEncoding.DecodeString(encoded)
			require.NoError(t, err)
			require.Equal(t, formatPNG, SniffImageFormat(data))
			images = append(images, data)
		}
		return images
	}

	t.Run("non-stream: one message with every image", func(t *testing.T) {
		recorder, info, usage, apiErr := respond(t, false, true, archive.Bytes())

		require.Nil(t, apiErr)
		assert.Equal(t, delivered, usage)
		assert.Equal(t, "application/json", recorder.Header().Get("Content-Type"))
		var response struct {
			ID      string `json:"id"`
			Object  string `json:"object"`
			Model   string `json:"model"`
			Choices []struct {
				Index        int    `json:"index"`
				FinishReason string `json:"finish_reason"`
				Message      struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
			Usage struct {
				PromptTokens     int `json:"prompt_tokens"`
				CompletionTokens int `json:"completion_tokens"`
				TotalTokens      int `json:"total_tokens"`
			} `json:"usage"`
		}
		require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
		assert.Equal(t, "chatcmpl-req-1", response.ID)
		assert.Equal(t, "chat.completion", response.Object)
		assert.Equal(t, "nai-diffusion-4-5-full", response.Model)
		require.Len(t, response.Choices, 1)
		assert.Equal(t, "stop", response.Choices[0].FinishReason)
		assert.Equal(t, "assistant", response.Choices[0].Message.Role)
		images := markdownPNGs(t, response.Choices[0].Message.Content)
		require.Len(t, images, 2)
		assert.Equal(t, red, images[0])
		assert.Equal(t, [3]int{prompt, 2 * 1290, prompt + 2*1290}, [3]int{response.Usage.PromptTokens, response.Usage.CompletionTokens, response.Usage.TotalTokens})
		assert.Equal(t, 2.0, info.PriceData.OtherRatios()["n"], "billed per image received")
		assert.False(t, info.PerformanceWholeOutput, "a non-stream response's throughput spans the request anyway")
	})

	for _, includeUsage := range []bool{true, false} {
		t.Run(fmt.Sprintf("stream, include_usage %t", includeUsage), func(t *testing.T) {
			recorder, info, usage, apiErr := respond(t, true, includeUsage, archive.Bytes())

			require.Nil(t, apiErr)
			assert.Equal(t, delivered, usage)
			assert.True(t, info.PerformanceWholeOutput, "the images arrived whole: throughput spans the request")
			assert.Equal(t, "text/event-stream", recorder.Header().Get("Content-Type"))
			events := streamedEvents(t, recorder.Body.String())
			wantEvents := 6
			if !includeUsage {
				wantEvents = 5
			}
			require.Len(t, events, wantEvents, recorder.Body.String())
			for _, event := range events[:len(events)-1] {
				assert.Equal(t, "chat.completion.chunk", event.data["object"])
				assert.Equal(t, "chatcmpl-req-1", event.data["id"])
				assert.Equal(t, "nai-diffusion-4-5-full", event.data["model"])
			}
			delta := func(i int) map[string]any {
				return events[i].data["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any)
			}
			assert.Equal(t, map[string]any{"role": "assistant", "content": ""}, delta(0))
			first, second := delta(1)["content"].(string), delta(2)["content"].(string)
			assert.Equal(t, [][]byte{red}, markdownPNGs(t, first), "one whole image per chunk")
			require.True(t, strings.HasPrefix(second, "\n\n"))
			assert.Len(t, markdownPNGs(t, strings.TrimPrefix(second, "\n\n")), 1)
			assert.Equal(t, "stop", events[3].data["choices"].([]any)[0].(map[string]any)["finish_reason"])
			if includeUsage {
				chunkUsage := events[4].data["usage"].(map[string]any)
				assert.Equal(t, float64(prompt), chunkUsage["prompt_tokens"])
				assert.Equal(t, 2*1290.0, chunkUsage["completion_tokens"])
				assert.Equal(t, float64(prompt+2*1290), chunkUsage["total_tokens"])
				assert.Empty(t, events[4].data["choices"])
			}
			assert.Equal(t, map[string]any{"[DONE]": true}, events[len(events)-1].data)
			assert.Equal(t, 2.0, info.PriceData.OtherRatios()["n"])
			assert.Equal(t, relaycommon.StreamEndReasonDone, info.StreamStatus.EndReason)
		})
	}

	// NovelAI was asked for the 2 images billing reserved: a third is
	// neither delivered nor billed.
	t.Run("more images than asked for", func(t *testing.T) {
		var archive bytes.Buffer
		writer := zip.NewWriter(&archive)
		for i := range 3 {
			entry, err := writer.Create(fmt.Sprintf("image_%d.png", i))
			require.NoError(t, err)
			_, err = entry.Write(red)
			require.NoError(t, err)
		}
		require.NoError(t, writer.Close())

		recorder, info, _, apiErr := respond(t, false, true, archive.Bytes())

		require.Nil(t, apiErr)
		var response struct {
			Choices []struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
		}
		require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
		require.Len(t, response.Choices, 1)
		assert.Len(t, markdownPNGs(t, response.Choices[0].Message.Content), 2)
		assert.Equal(t, 2.0, info.PriceData.OtherRatios()["n"])
	})

	// NovelAI made one of the 2 images asked for: the usage counts the one
	// delivered and billed, in the response and in the log.
	t.Run("fewer images than asked for", func(t *testing.T) {
		var archive bytes.Buffer
		writer := zip.NewWriter(&archive)
		entry, err := writer.Create("image_0.png")
		require.NoError(t, err)
		_, err = entry.Write(red)
		require.NoError(t, err)
		require.NoError(t, writer.Close())
		one := &dto.Usage{PromptTokens: prompt, CompletionTokens: 1290, TotalTokens: prompt + 1290, PromptTokensDetails: dto.InputTokenDetails{TextTokens: prompt}}
		for _, stream := range []bool{false, true} {
			recorder, info, usage, apiErr := respond(t, stream, true, archive.Bytes())

			require.Nil(t, apiErr)
			assert.Equal(t, one, usage)
			assert.Equal(t, 1.0, info.PriceData.OtherRatios()["n"])
			var reported map[string]any
			if stream {
				events := streamedEvents(t, recorder.Body.String())
				require.Len(t, events, 5, recorder.Body.String())
				reported = events[3].data["usage"].(map[string]any)
			} else {
				var response map[string]any
				require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
				reported = response["usage"].(map[string]any)
			}
			assert.Equal(t, []float64{float64(prompt), 1290, float64(prompt + 1290)}, []float64{reported["prompt_tokens"].(float64), reported["completion_tokens"].(float64), reported["total_tokens"].(float64)})
		}
	})

	t.Run("a 2xx without images is final", func(t *testing.T) {
		for _, stream := range []bool{false, true} {
			recorder, info, usage, apiErr := respond(t, stream, true, []byte(`{"statusCode":500,"message":"Error generating image"}`))

			require.NotNil(t, apiErr)
			assert.Nil(t, usage)
			assert.Equal(t, http.StatusBadGateway, apiErr.StatusCode)
			assert.True(t, types.IsSkipRetryError(apiErr))
			assert.Equal(t, 3.0, info.PriceData.OtherRatios()["n"], "the failed request is refunded, not settled")
			if stream {
				events := streamedEvents(t, recorder.Body.String())
				require.Len(t, events, 1, "the role chunk went out first")
			} else {
				assert.Empty(t, recorder.Body.String())
			}
		}
	})
}

// One image counts as 1290 tokens (Gemini's documented size of one
// generated image up to 1024x1024) scaled by its area and rounded up; the
// area counts at most NovelAI's 3,145,728-pixel canvas.
func TestImageTokens(t *testing.T) {
	for _, tc := range []struct{ width, height, want int }{
		{1024, 1024, 1290},
		{832, 1216, 1245}, // 1290 x 1,011,712 / 1,048,576 = 1244.7
		{1216, 832, 1245},
		{1024, 1536, 1935},
		{64, 64, 6},        // 5.04
		{1728, 1728, 3674}, // 3673.48
		{2048, 1536, 3870}, // NovelAI's largest canvas
		{65_536, 65_536, 3870},
		{0, -5, 1},
	} {
		assert.Equal(t, tc.want, ImageTokens(tc.width, tc.height), "%dx%d", tc.width, tc.height)
	}
}

// A NovelAI request counts as NovelAI reads it: the text of its V4
// captions (characters included) or else of input, and of its negative
// captions or else negative_prompt (or uc); its canvas, NovelAI's 832x1216
// by default; and as input images its img2img or infill source (not the
// mask) and each vibe or Precise Reference image, as base64 or as the
// cached lists of a multipart form. A key repeated in another case counts
// at its largest, one repeated inside a caption at all its values. V3 has no
// V4 captions and reads input and negative_prompt; for a model without a
// profile each side counts the larger of its caption and its plain prompt.
func TestRequestTokens(t *testing.T) {
	const model = "nai-diffusion-5-full"
	estimateFor := func(model string, texts ...string) int {
		total := 0
		for _, text := range texts {
			total += tokenkit.Estimate(model, text)
		}
		return total
	}
	estimate := func(texts ...string) int { return estimateFor(model, texts...) }
	long := strings.Repeat("masterpiece, best quality, 1girl, detailed background, ", 8)
	require.Greater(t, estimate(long), estimate("a", "b")+10, "a prompt much longer than a word")
	square := `"width":1024,"height":1024`
	references := func(count int) string {
		list := make([]string, count)
		for i := range list {
			list[i] = `"dmliZQ=="`
		}
		return "[" + strings.Join(list, ",") + "]"
	}
	for _, tc := range []struct {
		name string
		body string
		want GenerationTokens
	}{
		{"V4 captions count once, with their characters",
			`{"input":"1girl, very aesthetic","model":"` + model + `","action":"generate","parameters":{"width":832,"height":1216,"negative_prompt":"lowres, bad hands",` +
				`"v4_prompt":{"caption":{"base_caption":"1girl, very aesthetic","char_captions":[{"char_caption":"girl, red hair","centers":[{"x":0.5,"y":0.5}]}]},"use_order":true},` +
				`"v4_negative_prompt":{"caption":{"base_caption":"lowres, bad hands","char_captions":[{"char_caption":"blurry"}]}}}}`,
			GenerationTokens{Text: estimate("1girl, very aesthetic", "girl, red hair", "lowres, bad hands", "blurry"), PerImage: 1245}},
		{"input and negative_prompt without captions",
			`{"input":"a cat","model":"` + model + `","parameters":{` + square + `,"negative_prompt":"lowres"}}`,
			GenerationTokens{Text: estimate("a cat", "lowres"), PerImage: 1290}},
		{"uc without negative_prompt",
			`{"input":"a cat","model":"` + model + `","parameters":{` + square + `,"uc":"lowres"}}`,
			GenerationTokens{Text: estimate("a cat", "lowres"), PerImage: 1290}},
		{"NovelAI's default canvas", `{"input":"a cat","model":"` + model + `"}`, GenerationTokens{Text: estimate("a cat"), PerImage: 1245}},
		{"a side that is not a positive whole number keeps its default",
			`{"input":"a cat","model":"` + model + `","parameters":{"width":"1024","height":1000.5}}`,
			GenerationTokens{Text: estimate("a cat"), PerImage: 1245}},
		{"one side given", `{"input":"a cat","model":"` + model + `","parameters":{"width":1024}}`, GenerationTokens{Text: estimate("a cat"), PerImage: 1532}},
		{"an empty prompt counts 1", `{"input":"","model":"` + model + `"}`, GenerationTokens{Text: 1, PerImage: 1245}},
		{"img2img counts its source",
			`{"input":"a cat","model":"` + model + `","action":"img2img","parameters":{` + square + `,"image":"aW1n","strength":0.7}}`,
			GenerationTokens{Text: estimate("a cat"), InputImages: 1290, PerImage: 1290}},
		{"infill counts its source, not its mask",
			`{"input":"a cat","model":"` + model + `-inpainting","action":"infill","parameters":{` + square + `,"image":"aW1n","mask":"bWFzaw=="}}`,
			GenerationTokens{Text: estimate("a cat"), InputImages: 1290, PerImage: 1290}},
		{"a multipart form names its source part",
			`{"input":"a cat","model":"` + model + `","action":"img2img","parameters":{` + square + `,"image":"image","image_cache_secret_key":"ab12"}}`,
			GenerationTokens{Text: estimate("a cat"), InputImages: 1290, PerImage: 1290}},
		{"each vibe and reference image counts, base64 or cached",
			`{"input":"a cat","model":"` + model + `","parameters":{` + square + `,"reference_image_multiple":["dmliZQ==","dmliZQ==",""],"reference_strength_multiple":[0.6,0.6,0.6],` +
				`"director_reference_images_cached":[{"cache_secret_key":"a","data":"director_ref_0"},{"cache_secret_key":"b"},{"cache_secret_key":"c","data":"director_ref_2"}]}}`,
			GenerationTokens{Text: estimate("a cat"), InputImages: 5 * 1290, PerImage: 1290}},
		{"a list sent both ways counts once",
			`{"input":"a cat","model":"` + model + `","parameters":{` + square + `,"reference_image_multiple":["dmliZQ=="],"reference_image_multiple_cached":[{"cache_secret_key":"a","data":"ref_multiple_0"}]}}`,
			GenerationTokens{Text: estimate("a cat"), InputImages: 1290, PerImage: 1290}},
		{"a reference list counts at most 16 images",
			`{"input":"a cat","model":"` + model + `","parameters":{` + square + `,"reference_image_multiple":` + references(20) + `}}`,
			GenerationTokens{Text: estimate("a cat"), InputImages: 16 * 1290, PerImage: 1290}},
		{"a key repeated in another case counts at its largest",
			`{"input":"a cat","model":"` + model + `","parameters":{"width":64,"Width":1024,"height":1024}}`,
			GenerationTokens{Text: estimate("a cat"), PerImage: 1290}},
		// JSON.parse and Python's json keep the last of a repeated key.
		{"a key repeated inside a caption counts all its values",
			`{"input":"a","model":"` + model + `","parameters":{` + square + `,"v4_prompt":{"caption":{"base_caption":"a","base_caption":"` + long + `",` +
				`"char_captions":[{"char_caption":"b","char_caption":"` + long + `"}]}},"v4_negative_prompt":{"caption":{"base_caption":"b"},"caption":{"base_caption":"` + long + `"}}}}`,
			GenerationTokens{Text: estimate("a", long, "b", long, "b", long), PerImage: 1290}},
		{"V3 reads input and negative_prompt, not V4 captions",
			`{"input":"` + long + `","model":"nai-diffusion-3","parameters":{` + square + `,"negative_prompt":"` + long + `",` +
				`"v4_prompt":{"caption":{"base_caption":"","char_captions":[]}},"v4_negative_prompt":{"caption":{"base_caption":"a"}}}}`,
			GenerationTokens{Text: estimateFor("nai-diffusion-3", long, long), PerImage: 1290}},
		{"V3 reads uc without negative_prompt",
			`{"input":"a cat","model":"nai-diffusion-furry-3","parameters":{` + square + `,"uc":"` + long + `","v4_prompt":{"caption":{"base_caption":"` + long + `"}}}}`,
			GenerationTokens{Text: estimateFor("nai-diffusion-furry-3", "a cat", long), PerImage: 1290}},
		{"a model without a profile counts each side's larger prompt",
			`{"input":"` + long + `","model":"nai-diffusion-9","parameters":{` + square + `,"negative_prompt":"lowres",` +
				`"v4_prompt":{"caption":{"base_caption":"a"}},"v4_negative_prompt":{"caption":{"base_caption":"` + long + `","char_captions":[{"char_caption":"b"}]}}}}`,
			GenerationTokens{Text: estimateFor("nai-diffusion-9", long) + estimateFor("nai-diffusion-9", long, "b"), PerImage: 1290}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, RequestTokens([]byte(tc.body)))
		})
	}
}

// A converted request counts as the native routes count the request NovelAI
// receives (RequestTokens of its body): its final prompts, presets and
// characters included, its canvas, its source image (the infill mask is not
// an input image) and the references it passes through.
func TestBuildGenerationCountsTheRequestNovelAIReceives(t *testing.T) {
	require.NoError(t, i18n.Init())
	source := testImage(96, 64, solid(color.White))
	mask := testImage(96, 64, func(x, y int) color.Color {
		if x >= 48 {
			return color.NRGBA{}
		}
		return color.NRGBA{A: 255}
	})
	const model = "nai-diffusion-4-5-full"
	for _, tc := range []struct {
		name        string
		intent      GenerationIntent
		characters  []string
		inputImages int
	}{
		{"generation with a negative prompt and characters", GenerationIntent{Prompt: "1girl", Size: "1024x1024",
			Extras: map[string]json.RawMessage{"negative_prompt": raw(`"bad hands"`), "characterPrompts": raw(`[{"prompt":"girl, red hair","uc":"blurry"}]`)}}, []string{"girl, red hair", "blurry"}, 0},
		{"img2img", GenerationIntent{Prompt: "1girl", Size: "1024x1024", Image: source}, nil, 1},
		{"infill", GenerationIntent{Prompt: "1girl", Size: "1024x1024", Image: source, Mask: mask}, nil, 1},
		{"vibes passed through", GenerationIntent{Prompt: "1girl", Size: "1024x1024",
			Parameters: map[string]json.RawMessage{"reference_image_multiple": raw(`["dmliZQ==","dmliZQ=="]`), "reference_strength_multiple": raw(`[0.6,0.6]`)}}, nil, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.intent.Model, tc.intent.N = model, 2
			generation, parameters := buildParameters(t, tc.intent)
			input, negative := generation.Body["input"].(string), parameters["negative_prompt"].(string)
			assert.Contains(t, negative, "lowres", "the UC preset is counted")
			text := tokenkit.Estimate(generation.Model, input) + tokenkit.Estimate(generation.Model, negative)
			for _, character := range tc.characters {
				text += tokenkit.Estimate(generation.Model, character)
			}
			assert.Equal(t, GenerationTokens{Text: text, InputImages: tc.inputImages * 1290, PerImage: 1290}, generation.Tokens)
			assert.Equal(t, RequestTokens(mustMarshal(t, generation.Body)), generation.Tokens, "as the native routes count the same body")
			assert.Equal(t, &dto.Usage{
				PromptTokens: text + tc.inputImages*1290, CompletionTokens: 2 * 1290, TotalTokens: text + (tc.inputImages+2)*1290,
				PromptTokensDetails: dto.InputTokenDetails{TextTokens: text, ImageTokens: tc.inputImages * 1290},
			}, generation.Tokens.Usage(2))
		})
	}
}

// The HD canvas is each side times 1.5, rounded down and then to the nearest
// multiple of 64 with ties up, as NovelAI's client sends its Enhance; there is
// none past NovelAI's 3,145,728 pixels or when the rounding stretches one
// side against the other by more than 3%. The rows the web client does not
// offer 1.5x for (16:9, 4:5, 704x1216) are enhanced as it enhances its
// hard-coded 832x1216.
func TestHDCanvas(t *testing.T) {
	for _, tc := range []struct {
		width, height int
		want          [2]int
		ok            bool
	}{
		{832, 1216, [2]int{1280, 1856}, true},
		{1216, 832, [2]int{1856, 1280}, true},
		{1024, 1024, [2]int{1536, 1536}, true},
		{896, 1152, [2]int{1344, 1728}, true},
		{1152, 896, [2]int{1728, 1344}, true},
		{768, 1344, [2]int{1152, 2048}, true},
		{1344, 768, [2]int{2048, 1152}, true},
		{896, 1088, [2]int{1344, 1664}, true},
		{1088, 896, [2]int{1664, 1344}, true},
		{640, 1536, [2]int{960, 2304}, true},
		{1536, 640, [2]int{2304, 960}, true},
		{704, 1216, [2]int{1088, 1856}, true},
		{640, 640, [2]int{960, 960}, true},
		{512, 512, [2]int{768, 768}, true},
		{1152, 1152, [2]int{1728, 1728}, true},
		{1024, 1536, [2]int{1536, 2304}, false},
		{1536, 1024, [2]int{2304, 1536}, false},
		{1792, 1024, [2]int{2688, 1536}, false},
		{1024, 1792, [2]int{1536, 2688}, false},
		{1472, 1472, [2]int{2240, 2240}, false},
		{1088, 1920, [2]int{1664, 2880}, false},
		{448, 1024, [2]int{704, 1536}, false},
		{64, 1024, [2]int{128, 1536}, false},
	} {
		t.Run(fmt.Sprintf("%dx%d", tc.width, tc.height), func(t *testing.T) {
			w, h, ok := hdCanvas(tc.width, tc.height)
			assert.Equal(t, tc.ok, ok)
			assert.Equal(t, tc.want, [2]int{w, h})
		})
	}
}

// The enhance prompt gets NovelAI's ", -2::upscaled, blurry::," as its web
// client splices it: before the first Text: section (from the separator in
// front of it), otherwise at the end, and not when the prompt already says
// "upscaled, blurry" in that case.
func TestHDPrompt(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"1girl, very aesthetic, masterpiece, no text", "1girl, very aesthetic, masterpiece, no text, -2::upscaled, blurry::,"},
		{"1girl, holding sign, very aesthetic, masterpiece, no text. Text: OPEN", "1girl, holding sign, very aesthetic, masterpiece, no text., -2::upscaled, blurry::, Text: OPEN"},
		{"Text: hi", ", -2::upscaled, blurry::,Text: hi"},
		{"a, upscaled, blurry", "a, upscaled, blurry"},
		{"context: x", "context: x, -2::upscaled, blurry::,"},
		{"a text::b", "a text::b, -2::upscaled, blurry::,"},
		{"a, Upscaled, Blurry", "a, Upscaled, Blurry, -2::upscaled, blurry::,"},
		{"a|Text: b", "a|Text: b, -2::upscaled, blurry::,"},
	} {
		assert.Equal(t, tc.want, hdPrompt(tc.in), tc.in)
	}
}

// What an enhance costs, as NovelAI's client prices it: the log names it.
func TestEnhanceAnlas(t *testing.T) {
	assert.Equal(t, 23, enhanceAnlas(2_375_680, 28, false, false))
	assert.Equal(t, 35, enhanceAnlas(2_375_680, 28, true, false))
	assert.Equal(t, 20, enhanceAnlas(2_375_680, 23, false, false))
	assert.Equal(t, 30, enhanceAnlas(2_375_680, 23, true, false))
	assert.Equal(t, 34, enhanceAnlas(2_359_296, 28, true, false))
	assert.Equal(t, 19, enhanceAnlas(2_375_680, 14, true, true))
}

// An enhance seed follows from the image's own seed and is never it: the
// reported seed reproduces the HD image too.
func TestHDSeed(t *testing.T) {
	assert.Equal(t, int64(2452104379), hdSeed(1234567890))
	assert.Equal(t, int64(2724067900), hdSeed(1))
	assert.Equal(t, int64(2133847276), hdSeed(MaxSeed))
	for seed := int64(1); seed <= 10_000; seed++ {
		derived := hdSeed(seed)
		require.NotEqual(t, seed, derived)
		require.GreaterOrEqual(t, derived, int64(2))
		require.LessOrEqual(t, derived, int64(MaxSeed))
		require.Equal(t, derived, hdSeed(seed))
	}
}

// hdPNG is a PNG of width x height in one colour.
func hdPNG(width, height int, fill color.Color) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	draw.Draw(img, img.Bounds(), image.NewUniform(fill), image.Point{}, draw.Src)
	var buffer bytes.Buffer
	_ = png.Encode(&buffer, img)
	return buffer.Bytes()
}

// hdZip is NovelAI's answer to a generation: a zip of image_0.png, ...
func hdZip(images ...[]byte) []byte {
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	for i, data := range images {
		entry, _ := writer.Create(fmt.Sprintf("image_%d.png", i))
		_, _ = entry.Write(data)
	}
	_ = writer.Close()
	return archive.Bytes()
}

// hdBaseColor is the colour of base image i in the HD tests, hdColor that of
// an HD image.
func hdBaseColor(i int) color.NRGBA { return color.NRGBA{R: uint8(20 + 60*i), G: 140, B: 60, A: 255} }

var hdColor = color.NRGBA{R: 255, B: 255, A: 255}

// enhanceRequest plans HD from sent, the body as it went to NovelAI, and
// returns the enhance request of its first image, from a base image of the
// generation's canvas.
func enhanceRequest(t *testing.T, sent []byte, generation *Generation) (*hdPlan, []byte) {
	t.Helper()
	outbound, closer, err := relaycommon.NewOutboundJSONBody(sent)
	require.NoError(t, err)
	defer closer.Close()
	plan, reason := planHD(outbound, generation)
	require.NotNil(t, plan, reason)
	source, err := enhanceSource(context.Background(), hdPNG(plan.baseWidth, plan.baseHeight, hdBaseColor(0)), image.Pt(plan.baseWidth, plan.baseHeight), plan.width, plan.height)
	require.NoError(t, err)
	body, err := plan.requestBody(source, hdSeed(plan.seed))
	require.NoError(t, err)
	return plan, body
}

// enhanceJSON is an enhance request decoded, with its image replaced by
// "PNG WxH" once it decodes as an opaque PNG of the HD canvas.
func enhanceJSON(t *testing.T, plan *hdPlan, body []byte) map[string]any {
	t.Helper()
	var decoded map[string]any
	require.NoError(t, common.Unmarshal(body, &decoded))
	parameters := decoded["parameters"].(map[string]any)
	source := decodedBase64Image(t, parameters["image"])
	assert.Equal(t, image.Pt(plan.width, plan.height), source.Bounds().Size(), "the image is the HD canvas")
	opaque, ok := source.(interface{ Opaque() bool })
	assert.True(t, ok && opaque.Opaque(), "the image is opaque")
	parameters["image"] = fmt.Sprintf("PNG %dx%d", source.Bounds().Dx(), source.Bounds().Dy())
	return decoded
}

// The enhance request of every family that gets HD, from the golden base
// requests (prompt "1girl, cat ears", negative "bad hands", seed 1234567890,
// auto size 1024x1024 → 1536x1536): the body as sent with only the enhance
// keys changed (img2img, the HD canvas and image, strength 0.5, noise 0, the
// seed hdSeed gives and its extra noise seed one below, no colour
// correction, one sample), NovelAI's prompt addition on V4.5 and V5 in input
// and its V4 caption, and Variety+ computed at the HD canvas as the web
// client computes it. The presets the base carries are not added again.
// Run with -update to rewrite testdata/requests/*-hd.json after a
// deliberate change, and review the diff.
func TestEnhanceGoldenRequests(t *testing.T) {
	require.NoError(t, i18n.Init())
	extras := map[string]json.RawMessage{"negative_prompt": raw(`"bad hands"`), "seed": raw("1234567890")}
	type variant struct {
		name   string
		intent GenerationIntent
	}
	var variants []variant
	for _, model := range []string{
		"nai-diffusion-4-curated-preview", "nai-diffusion-4-full", "nai-diffusion-4-5-curated", "nai-diffusion-4-5-full",
		"nai-diffusion-5-full", "nai-diffusion-5-curated", "nai-diffusion-5-full-medium",
	} {
		variants = append(variants, variant{model + "-hd", GenerationIntent{Model: model, Prompt: "1girl, cat ears", N: 1, Quality: "hd", Extras: extras}})
	}
	variety := maps.Clone(extras)
	variety["variety"] = raw("true")
	variants = append(variants,
		// The web client's captured Variety+ at 1280x1856: 88.87784456804029.
		variant{"nai-diffusion-4-5-full-variety-hd", GenerationIntent{Model: "nai-diffusion-4-5-full", Prompt: "1girl, cat ears", Size: "832x1216", N: 1, Quality: "hd", Extras: variety}},
		// The addition goes before the Text: section.
		variant{"nai-diffusion-5-full-text-block-hd", GenerationIntent{Model: "nai-diffusion-5-full", Prompt: "1girl, holding sign, Text: OPEN", N: 1, Quality: "hd", Extras: extras}},
	)
	for _, tc := range variants {
		t.Run(tc.name, func(t *testing.T) {
			generation, apiErr := BuildGeneration(nil, tc.intent)
			require.Nil(t, apiErr)
			require.True(t, generation.HD)
			plan, body := enhanceRequest(t, mustMarshal(t, generation.RequestBody(false)), generation)
			got, err := common.IndentJson(mustMarshal(t, enhanceJSON(t, plan, body)))
			require.NoError(t, err)
			got = append(got, '\n')
			path := filepath.Join("testdata", "requests", tc.name+".json")
			if *updateGolden {
				require.NoError(t, os.WriteFile(path, got, 0o644))
			}
			want, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.JSONEq(t, string(want), string(got))
		})
	}

	sigma := func(t *testing.T, model string, parameters map[string]json.RawMessage) any {
		t.Helper()
		generation, apiErr := BuildGeneration(nil, GenerationIntent{Model: model, Prompt: "a cat", N: 1, Extras: extras, Parameters: parameters})
		require.Nil(t, apiErr)
		plan, body := enhanceRequest(t, mustMarshal(t, generation.RequestBody(false)), generation)
		return enhanceJSON(t, plan, body)["parameters"].(map[string]any)["skip_cfg_above_sigma"]
	}
	t.Run("Variety+ at the HD canvas", func(t *testing.T) {
		on := map[string]json.RawMessage{"variety": raw("true")}
		assert.Equal(t, 88.57083900622827, sigma(t, "nai-diffusion-4-5-full", on), "V4.5 at 1536x1536, as the web client sends it")
		assert.Equal(t, 29.014585191695467, sigma(t, "nai-diffusion-4-full", on), "V4 at 1536x1536")
		assert.Equal(t, 45.0, sigma(t, "nai-diffusion-4-5-full", map[string]json.RawMessage{"skip_cfg_above_sigma": raw("30")}), "a client's own value is scaled")
		assert.Nil(t, sigma(t, "nai-diffusion-4-5-full", nil), "off stays off")
	})

	t.Run("an override's values and the keys the relay does not know go out as sent", func(t *testing.T) {
		generation, apiErr := BuildGeneration(nil, GenerationIntent{Model: "nai-diffusion-4-5-full", Prompt: "a cat", N: 1, Extras: extras})
		require.Nil(t, apiErr)
		var body, parameters map[string]json.RawMessage
		require.NoError(t, common.Unmarshal(mustMarshal(t, generation.Body), &body))
		require.NoError(t, common.Unmarshal(body["parameters"], &parameters))
		parameters["steps"], parameters["future_key"] = raw("28"), raw(`{"kept":[1,2.50]}`)
		body["parameters"] = mustMarshal(t, parameters)
		plan, enhance := enhanceRequest(t, mustMarshal(t, body), generation)
		assert.Contains(t, string(enhance), `"future_key":{"kept":[1,2.50]}`)
		assert.Contains(t, string(enhance), `"steps":28`)
		assert.Equal(t, 28, plan.steps, "the Anlas the log names are those of the steps sent")
	})

	t.Run("a stream base's stream mode is not sent", func(t *testing.T) {
		generation, apiErr := BuildGeneration(nil, GenerationIntent{Model: "nai-diffusion-4-5-full", Prompt: "a cat", N: 1, Extras: extras})
		require.Nil(t, apiErr)
		plan, body := enhanceRequest(t, mustMarshal(t, generation.RequestBody(true)), generation)
		assert.NotContains(t, enhanceJSON(t, plan, body)["parameters"], "stream")
	})
}

// convertRequest converts an OpenAI-format request on path (images
// generations or edits, or chat completions) for a NovelAI channel with
// settings, as the relays do: its generation and the parameters it sends, or
// the conversion's error.
func convertRequest(t *testing.T, path, body string, settings dto.ChannelOtherSettings) (*Generation, map[string]any, *types.NewAPIError) {
	t.Helper()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeNovelAI, ChannelOtherSettings: settings}}
	adaptor := &Adaptor{}
	var converted any
	var err error
	if path == "/v1/chat/completions" {
		request := &dto.GeneralOpenAIRequest{}
		require.NoError(t, common.UnmarshalBodyReusable(c, request))
		info.RelayMode = relayconstant.RelayModeChatCompletions
		converted, err = adaptor.ConvertOpenAIRequest(c, info, request)
	} else {
		request := &dto.ImageRequest{}
		require.NoError(t, common.UnmarshalBodyReusable(c, request))
		info.RelayMode = relayconstant.RelayModeImagesGenerations
		if path == "/v1/images/edits" {
			info.RelayMode = relayconstant.RelayModeImagesEdits
		}
		converted, err = adaptor.ConvertImageRequest(c, info, *request)
	}
	if err != nil {
		var apiErr *types.NewAPIError
		require.ErrorAs(t, err, &apiErr)
		return nil, nil, apiErr
	}
	var sent map[string]any
	require.NoError(t, common.Unmarshal(mustMarshal(t, converted), &sent))
	return adaptor.generation, sent["parameters"].(map[string]any), nil
}

// HD is on by default for a text-to-image request of V4 or later, on the
// images routes and chat. The channel turns it off for good (a request's
// hd true does not override it), and a request turns it off with hd false
// (at the top level, in extra_fields or extra_body, or in parameters, which
// NovelAI never receives) or quality low; any other quality leaves it on.
// Edits, img2img, V3, transparent backgrounds, reference images and canvases
// without an HD canvas get none. The plan checks again what was sent: a
// parameter override can take a request out of HD, and a body that cannot be
// read again or is too large gets none.
func TestHDEligibility(t *testing.T) {
	require.NoError(t, i18n.Init())
	convert := convertRequest
	source := "data:image/png;base64," + base64.StdEncoding.EncodeToString(testImage(64, 64, solid(color.White)))
	off := dto.ChannelOtherSettings{NovelAIHDDisabled: true}
	const generations, edits, chat = "/v1/images/generations", "/v1/images/edits", "/v1/chat/completions"
	cat := func(extra string) string { return `{"model":"nai-diffusion-4-5-full","prompt":"a cat"` + extra + `}` }
	chatCat := func(extra string) string {
		return `{"model":"nai-diffusion-4-5-full","messages":[{"role":"user","content":"a cat"}]` + extra + `}`
	}
	for _, tc := range []struct {
		name, path, body string
		settings         dto.ChannelOtherSettings
		hd               bool
	}{
		// HD costs Anlas the user pays for: it runs only when asked.
		{"not asked", generations, cat(""), dto.ChannelOtherSettings{}, false},
		{"hd true", generations, cat(`,"hd":true`), dto.ChannelOtherSettings{}, true},
		{"hd true in extra_fields", generations, cat(`,"extra_fields":{"hd":true}`), dto.ChannelOtherSettings{}, true},
		{"hd true in parameters", generations, cat(`,"parameters":{"hd":true}`), dto.ChannelOtherSettings{}, true},
		{"the channel turned it off", generations, cat(`,"hd":true`), off, false},
		{"hd false at the top level", generations, cat(`,"hd":false`), dto.ChannelOtherSettings{}, false},
		{"hd false in extra_fields", generations, cat(`,"extra_fields":{"hd":false}`), dto.ChannelOtherSettings{}, false},
		{"hd false in parameters", generations, cat(`,"parameters":{"hd":false}`), dto.ChannelOtherSettings{}, false},
		{"hd true in parameters on a channel that turned it off", generations, cat(`,"parameters":{"hd":true}`), off, false},
		{"quality low", generations, cat(`,"quality":"low"`), dto.ChannelOtherSettings{}, false},
		{"quality standard", generations, cat(`,"quality":"standard"`), dto.ChannelOtherSettings{}, false},
		{"quality auto", generations, cat(`,"quality":"auto"`), dto.ChannelOtherSettings{}, false},
		{"quality hd", generations, cat(`,"quality":"hd"`), dto.ChannelOtherSettings{}, true},
		{"quality high", generations, cat(`,"quality":"HIGH"`), dto.ChannelOtherSettings{}, true},
		{"quality hd with hd false", generations, cat(`,"quality":"hd","hd":false`), dto.ChannelOtherSettings{}, false},
		{"quality low with hd true", generations, cat(`,"quality":"low","hd":true`), dto.ChannelOtherSettings{}, true},
		{"quality hd on a channel that turned it off", generations, cat(`,"quality":"hd"`), off, false},
		{"an edit", edits, cat(`,"hd":true,"image":"` + source + `"`), dto.ChannelOtherSettings{}, false},
		{"the image extension", generations, cat(`,"hd":true,"image":"` + source + `"`), dto.ChannelOtherSettings{}, false},
		{"V3", generations, `{"model":"nai-diffusion-3","prompt":"a cat","hd":true}`, dto.ChannelOtherSettings{}, false},
		{"Furry V3", generations, `{"model":"nai-diffusion-furry-3","prompt":"a cat","hd":true}`, dto.ChannelOtherSettings{}, false},
		{"a transparent background", generations, `{"model":"nai-diffusion-5-full","prompt":"a cat","hd":true,"background":"transparent"}`, dto.ChannelOtherSettings{}, false},
		{"reference images", generations, cat(`,"hd":true,"parameters":{"reference_image_multiple":["dmliZQ=="],"reference_strength_multiple":[0.6]}`), dto.ChannelOtherSettings{}, false},
		{"1024x1536", generations, cat(`,"hd":true,"size":"1024x1536"`), dto.ChannelOtherSettings{}, false},
		{"1536x1024", generations, cat(`,"hd":true,"size":"1536x1024"`), dto.ChannelOtherSettings{}, false},
		{"1792x1024", generations, cat(`,"hd":true,"size":"1792x1024"`), dto.ChannelOtherSettings{}, false},
		{"768x1344, which the web client does not enhance", generations, cat(`,"hd":true,"size":"768x1344"`), dto.ChannelOtherSettings{}, true},
		{"n=2 at 1216x832", generations, cat(`,"hd":true,"n":2,"size":"1216x832"`), dto.ChannelOtherSettings{}, true},
		{"a chat", chat, chatCat(""), dto.ChannelOtherSettings{}, false},
		{"a chat with hd true in extra_body", chat, chatCat(`,"extra_body":{"hd":true}`), dto.ChannelOtherSettings{}, true},
		{"a chat with hd true", chat, chatCat(`,"hd":true`), dto.ChannelOtherSettings{}, true},
		{"a chat on a channel that turned it off", chat, chatCat(`,"hd":true`), off, false},
		{"a chat with hd false in extra_body", chat, chatCat(`,"extra_body":{"hd":false}`), dto.ChannelOtherSettings{}, false},
		{"a chat with an image", chat, `{"model":"nai-diffusion-4-5-full","hd":true,"messages":[{"role":"user","content":[{"type":"text","text":"a cat"},{"type":"image_url","image_url":{"url":"` + source + `"}}]}]}`, dto.ChannelOtherSettings{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			generation, parameters, apiErr := convert(t, tc.path, tc.body, tc.settings)
			require.Nil(t, apiErr)
			assert.Equal(t, tc.hd, generation.HD, generation.hdSkip)
			assert.NotContains(t, parameters, "hd", "NovelAI never gets the relay's hd")
		})
	}
	t.Run("an hd that is not a boolean is a final 400", func(t *testing.T) {
		_, _, apiErr := convert(t, generations, cat(`,"hd":"yes"`), dto.ChannelOtherSettings{})
		require.NotNil(t, apiErr)
		assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)
		assert.True(t, types.IsSkipRetryError(apiErr))
		assert.Contains(t, apiErr.Error(), "hd")
	})

	t.Run("the plan checks the body as sent", func(t *testing.T) {
		generation, apiErr := BuildGeneration(nil, GenerationIntent{Model: "nai-diffusion-4-5-full", Prompt: "a cat", N: 1, Quality: "hd"})
		require.Nil(t, apiErr)
		sent := func(change func(body, parameters map[string]any)) io.Reader {
			var body map[string]any
			require.NoError(t, common.Unmarshal(mustMarshal(t, generation.Body), &body))
			change(body, body["parameters"].(map[string]any))
			outbound, closer, err := relaycommon.NewOutboundJSONBody(mustMarshal(t, body))
			require.NoError(t, err)
			t.Cleanup(func() { _ = closer.Close() })
			return outbound
		}
		plan, reason := planHD(sent(func(map[string]any, map[string]any) {}), generation)
		require.NotNil(t, plan, reason)
		assert.Equal(t, [4]int{1024, 1024, 1536, 1536}, [4]int{plan.baseWidth, plan.baseHeight, plan.width, plan.height})
		for name, change := range map[string]func(body, parameters map[string]any){
			"an override makes it an img2img":      func(body, _ map[string]any) { body["action"] = ActionImg2Img },
			"an override adds an image":            func(_, parameters map[string]any) { parameters["image"] = "iVBORw0KGgo=" },
			"an override adds reference images":    func(_, parameters map[string]any) { parameters["director_reference_images"] = []any{"dmliZQ=="} },
			"an override asks for transparency":    func(_, parameters map[string]any) { parameters["tag_hint_transparent_background"] = true },
			"an override moves the canvas past HD": func(_, parameters map[string]any) { parameters["width"], parameters["height"] = 1536, 1024 },
			"an override narrows the canvas":       func(_, parameters map[string]any) { parameters["width"], parameters["height"] = 448, 1024 },
		} {
			plan, reason := planHD(sent(change), generation)
			assert.Nil(t, plan, name)
			assert.NotEmpty(t, reason, name)
		}
		plan, reason = planHD(strings.NewReader(string(mustMarshal(t, generation.Body))), generation)
		assert.Nil(t, plan)
		assert.Equal(t, "body not replayable", reason, "the body before the override is not what NovelAI received")
		plan, _ = planHD(sent(func(_, parameters map[string]any) { parameters["padding"] = strings.Repeat("x", hdBodyLimit) }), generation)
		assert.Nil(t, plan, "a body past the limit")
	})
}

// An enhance source is the base image as NovelAI's client prepares it:
// stealth alpha cleaned (254 → 255, 1 → 0) on the colours as NovelAI sent
// them, flattened onto white, and scaled to exactly the HD canvas. A WebP base
// is read too; a base of another size than the canvas is refused.
func TestEnhanceSource(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 64, 64))
	draw.Draw(img, img.Bounds(), image.NewUniform(color.NRGBA{R: 10, G: 20, B: 30, A: 255}), image.Point{}, draw.Src)
	img.SetNRGBA(0, 0, color.NRGBA{R: 200, G: 100, B: 50, A: 254})
	img.SetNRGBA(1, 0, color.NRGBA{R: 10, G: 20, B: 30, A: 1})
	img.SetNRGBA(2, 0, color.NRGBA{A: 128})
	var buffer bytes.Buffer
	require.NoError(t, png.Encode(&buffer, img))
	base := buffer.Bytes()

	// At its own size the scaling keeps each pixel.
	source, err := enhanceSource(context.Background(), base, image.Pt(64, 64), 64, 64)
	require.NoError(t, err)
	flat := decodedBase64Image(t, source)
	pixel := func(x, y int) color.NRGBA { return color.NRGBAModel.Convert(flat.At(x, y)).(color.NRGBA) }
	assert.Equal(t, color.NRGBA{R: 200, G: 100, B: 50, A: 255}, pixel(0, 0), "alpha 254 is opaque, its colour as it was")
	assert.Equal(t, color.NRGBA{R: 255, G: 255, B: 255, A: 255}, pixel(1, 0), "alpha 1 is transparent, white once flattened")
	assert.Equal(t, color.NRGBA{R: 127, G: 127, B: 127, A: 255}, pixel(2, 0), "half-transparent black on white")
	assert.Equal(t, color.NRGBA{R: 10, G: 20, B: 30, A: 255}, pixel(3, 0))

	source, err = enhanceSource(context.Background(), base, image.Pt(64, 64), 96, 96)
	require.NoError(t, err)
	scaled := decodedBase64Image(t, source)
	assert.Equal(t, image.Pt(96, 96), scaled.Bounds().Size())
	opaque, ok := scaled.(interface{ Opaque() bool })
	assert.True(t, ok && opaque.Opaque())

	webp, err := base64.StdEncoding.DecodeString("UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA==")
	require.NoError(t, err)
	source, err = enhanceSource(context.Background(), webp, image.Pt(1, 1), 64, 64)
	require.NoError(t, err)
	assert.Equal(t, image.Pt(64, 64), decodedBase64Image(t, source).Bounds().Size(), "a WebP base")

	_, err = enhanceSource(context.Background(), base, image.Pt(128, 128), 192, 192)
	assert.EqualError(t, err, "the base image is 64x64, not the canvas")
}

// hdUpstream is NovelAI for the HD tests: it answers a generation with a zip
// of its n_samples PNGs at the canvas in hdBaseColor (or with base), and each
// enhance with the next queued answer, or a zip of one hdColor PNG at the
// enhance canvas. It records every request it got but the account reads
// (/user/subscription), which it counts and answers with the key's entry in
// subscriptions, else subscription, or with a 404 while that is empty: the
// account is not known.
type hdUpstream struct {
	mu                sync.Mutex
	calls             []hdCall
	base              func(w http.ResponseWriter, r *http.Request, call hdCall)
	enhances          []func(w http.ResponseWriter, r *http.Request, call hdCall)
	upscales          []func(w http.ResponseWriter, r *http.Request, call hdCall)
	subscription      string
	subscriptions     map[string]string
	subscriptionReads int
	// readKeys are the keys of the account reads, in order; onRead, when
	// set, runs before a read is answered.
	readKeys []string
	onRead   func(r *http.Request, key string)
}

// answerKeySubscriptions makes the account reads of each key answer its
// subscription for the rest of the test, and forgets the accounts read so
// far.
func (u *hdUpstream) answerKeySubscriptions(t *testing.T, subscriptions map[string]string) {
	u.mu.Lock()
	u.subscriptions = subscriptions
	u.mu.Unlock()
	accounts.Clear()
	t.Cleanup(func() {
		u.mu.Lock()
		u.subscriptions = nil
		u.mu.Unlock()
		accounts.Clear()
	})
}

// answerSubscription makes the account reads answer subscription (NovelAI's
// /user/subscription JSON) for the rest of the test, and forgets the
// accounts read so far.
func (u *hdUpstream) answerSubscription(t *testing.T, subscription string) {
	u.mu.Lock()
	saved := u.subscription
	u.subscription = subscription
	u.mu.Unlock()
	accounts.Clear()
	t.Cleanup(func() {
		u.mu.Lock()
		u.subscription = saved
		u.mu.Unlock()
		accounts.Clear()
	})
}

// reads is the number of account reads so far.
func (u *hdUpstream) reads() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.subscriptionReads
}

type hdCall struct {
	method, host, path, contentType, authorization string
	acceptSent                                     bool
	header                                         http.Header
	raw                                            []byte
	body                                           map[string]any
}

func (c hdCall) parameter(key string) any {
	parameters, _ := c.body["parameters"].(map[string]any)
	return parameters[key]
}

func (c hdCall) canvas() (int, int) {
	width, _ := c.parameter("width").(float64)
	height, _ := c.parameter("height").(float64)
	return int(width), int(height)
}

func newHDUpstream(t *testing.T) (*hdUpstream, *httptest.Server) {
	upstream := &hdUpstream{}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	return upstream, server
}

func (u *hdUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/user/subscription" {
		key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		u.mu.Lock()
		u.subscriptionReads++
		u.readKeys = append(u.readKeys, key)
		subscription := u.subscription
		if keyed, ok := u.subscriptions[key]; ok {
			subscription = keyed
		}
		onRead := u.onRead
		u.mu.Unlock()
		if onRead != nil {
			onRead(r, key)
		}
		w.Header().Set("Content-Type", "application/json")
		if subscription == "" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"statusCode":404,"message":"Not found"}`))
			return
		}
		_, _ = w.Write([]byte(subscription))
		return
	}
	data, _ := io.ReadAll(r.Body)
	call := hdCall{method: r.Method, host: r.Host, path: r.URL.Path, contentType: r.Header.Get("Content-Type"), authorization: r.Header.Get("Authorization"),
		header: r.Header.Clone(), raw: data}
	_, call.acceptSent = r.Header["Accept"]
	requestJSON := data
	if mediaType, params, _ := mime.ParseMediaType(call.contentType); mediaType == "multipart/form-data" {
		// A native client's form: its request part is the generation.
		form := multipart.NewReader(bytes.NewReader(data), params["boundary"])
		for part, err := form.NextPart(); err == nil; part, err = form.NextPart() {
			if part.FormName() == "request" {
				requestJSON, _ = io.ReadAll(part)
			}
		}
	}
	_ = common.Unmarshal(requestJSON, &call.body)
	u.mu.Lock()
	u.calls = append(u.calls, call)
	answer := u.base
	switch {
	case call.upscale():
		answer = upscaleAnswered
		if len(u.upscales) > 0 {
			answer, u.upscales = u.upscales[0], u.upscales[1:]
		}
	case call.body["action"] == ActionImg2Img:
		answer = nil
		if len(u.enhances) > 0 {
			answer, u.enhances = u.enhances[0], u.enhances[1:]
		}
	}
	u.mu.Unlock()
	if answer == nil {
		answer = hdAnswered
	}
	answer(w, r, call)
}

// hdAnswered is NovelAI's answer to call: its n_samples base images, or the
// HD image of an enhance.
func hdAnswered(w http.ResponseWriter, _ *http.Request, call hdCall) {
	width, height := call.canvas()
	var images [][]byte
	if call.body["action"] == ActionImg2Img {
		images = append(images, hdPNG(width, height, hdColor))
	} else {
		samples, _ := call.parameter("n_samples").(float64)
		for i := range int(samples) {
			images = append(images, hdPNG(width, height, hdBaseColor(i)))
		}
	}
	w.Header().Set("Content-Type", "application/zip")
	_, _ = w.Write(hdZip(images...))
}

// hdAnswer is a fixed answer.
func hdAnswer(status int, contentType string, body []byte) func(http.ResponseWriter, *http.Request, hdCall) {
	return func(w http.ResponseWriter, _ *http.Request, _ hdCall) {
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}
}

func (u *hdUpstream) enhance(answers ...func(http.ResponseWriter, *http.Request, hdCall)) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.enhances = append(u.enhances, answers...)
}

func (u *hdUpstream) recorded() []hdCall {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.calls)
}

// upscale queues the answers of the next upscale calls; any other gets
// upscaleAnswered.
func (u *hdUpstream) upscale(answers ...func(http.ResponseWriter, *http.Request, hdCall)) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.upscales = append(u.upscales, answers...)
}

// upscaleCalls are the upscale calls since the first before calls.
func (u *hdUpstream) upscaleCalls(before int) []hdCall {
	var calls []hdCall
	for _, call := range u.recorded()[before:] {
		if call.upscale() {
			calls = append(calls, call)
		}
	}
	return calls
}

// answerBase makes answer the base pass's answer for the rest of the test,
// and the one before it again after the test.
func (u *hdUpstream) answerBase(t *testing.T, answer func(http.ResponseWriter, *http.Request, hdCall)) {
	u.mu.Lock()
	previous := u.base
	u.base = answer
	u.mu.Unlock()
	t.Cleanup(func() {
		u.mu.Lock()
		u.base = previous
		u.mu.Unlock()
	})
}

// upscale tells a call to NovelAI's upscaler (at a forwarder's base path
// too).
func (c hdCall) upscale() bool {
	return strings.HasSuffix(c.path, upscalePath)
}

// upscaleInput is the size of the image an upscale call sent.
func (c hdCall) upscaleInput() (int, int) {
	encoded, _ := c.body["image"].(string)
	data, _ := base64.StdEncoding.DecodeString(encoded)
	config, _, _ := image.DecodeConfig(bytes.NewReader(data))
	return config.Width, config.Height
}

// upscaleColor is the colour of an upscaled image in the tests.
var upscaleColor = color.NRGBA{R: 250, G: 200, B: 10, A: 255}

// upscaleAnswered is NovelAI's answer to an upscale call: a zip of the image
// at twice its size.
func upscaleAnswered(w http.ResponseWriter, _ *http.Request, call hdCall) {
	width, height := call.upscaleInput()
	w.Header().Set("Content-Type", "application/x-zip-compressed")
	_, _ = w.Write(hdZip(hdPNG(2*width, 2*height, upscaleColor)))
}

// hdRun is a request the adaptor answered (runHD).
type hdRun struct {
	c        *gin.Context
	recorder *httptest.ResponseRecorder
	info     *relaycommon.RelayInfo
	adaptor  *Adaptor
	resp     *http.Response
	usage    *dto.Usage
	err      error
	apiErr   *types.NewAPIError
}

// runHD sends an OpenAI images generation, or a chat completion on
// /v1/chat/completions, through the adaptor as the relays do: the converted
// request as the replayable outbound body, DoRequest, and DoResponse when the
// base answered 200. ctx is the client's request; setup may change the
// context (its writer) before the send. The request asks for HD ("hd": true)
// unless body names "hd" itself.
func runHD(t *testing.T, ctx context.Context, meta relaycommon.ChannelMeta, path, body string, setup ...func(*gin.Context)) hdRun {
	t.Helper()
	if !strings.Contains(body, `"hd"`) {
		body = `{"hd":true,` + strings.TrimPrefix(body, "{")
	}
	return runConverted(t, ctx, meta, path, body, nil, setup...)
}

// runConverted is runHD for body as it is; prepare, when set, changes the
// relay's info (its bill, the billing session) before the send.
func runConverted(t *testing.T, ctx context.Context, meta relaycommon.ChannelMeta, path, body string, prepare func(*relaycommon.RelayInfo), setup ...func(*gin.Context)) hdRun {
	t.Helper()
	savedTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = savedTimeout })
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, path, strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	meta.ChannelType = constant.ChannelTypeNovelAI
	run := hdRun{c: c, recorder: recorder, adaptor: &Adaptor{}}
	run.info = &relaycommon.RelayInfo{ChannelMeta: &meta, RelayFormat: types.RelayFormatOpenAIImage, RelayMode: relayconstant.RelayModeImagesGenerations}
	var converted any
	var err error
	if path == "/v1/chat/completions" {
		request := &dto.GeneralOpenAIRequest{}
		require.NoError(t, common.UnmarshalBodyReusable(c, request))
		run.info.RelayMode, run.info.RelayFormat = relayconstant.RelayModeChatCompletions, types.RelayFormatOpenAI
		run.info.IsStream = request.Stream != nil && *request.Stream
		run.info.ShouldIncludeUsage, run.info.UpstreamModelName = run.info.IsStream, request.Model
		converted, err = run.adaptor.ConvertOpenAIRequest(c, run.info, request)
	} else {
		request := &dto.ImageRequest{}
		require.NoError(t, common.UnmarshalBodyReusable(c, request))
		run.info.IsStream, run.info.UpstreamModelName = request.Stream != nil && *request.Stream, request.Model
		run.info.ImageRequestCount, err = request.ImageCount(false)
		require.NoError(t, err)
		converted, err = run.adaptor.ConvertImageRequest(c, run.info, *request)
	}
	require.NoError(t, err)
	outbound, closer, err := relaycommon.NewOutboundJSONBody(mustMarshal(t, converted))
	require.NoError(t, err)
	defer closer.Close()
	for _, change := range setup {
		change(c)
	}
	if prepare != nil {
		prepare(run.info)
	}
	var requestBody io.Reader = outbound
	if value, ok := c.Get(countedBodyKey); ok {
		counted := value.(*countedBody)
		counted.ReplayableBody = outbound
		requestBody = counted
	}
	resp, err := run.adaptor.DoRequest(c, run.info, requestBody)
	if run.err = err; err != nil {
		return run
	}
	run.resp = resp.(*http.Response)
	if run.resp.StatusCode == http.StatusOK {
		usage, apiErr := run.adaptor.DoResponse(c, run.resp, run.info)
		run.apiErr = apiErr
		if usage != nil {
			run.usage = usage.(*dto.Usage)
		}
	}
	return run
}

// countedBody is a replayable request body that counts the readers opened on
// it and those closed. A runConverted setup that sets one under
// countedBodyKey has the request sent with it.
type countedBody struct {
	common.ReplayableBody
	opened, closed atomic.Int32
}

const countedBodyKey = "novelai_test_counted_body"

func (b *countedBody) NewReader() (io.ReadCloser, error) {
	reader, err := b.ReplayableBody.NewReader()
	if err != nil {
		return nil, err
	}
	b.opened.Add(1)
	return &countedReader{ReadCloser: reader, body: b}, nil
}

type countedReader struct {
	io.ReadCloser
	body *countedBody
	once sync.Once
}

func (r *countedReader) Close() error {
	r.once.Do(func() { r.body.closed.Add(1) })
	return r.ReadCloser.Close()
}

type hdImagesResponse struct {
	Data []struct {
		B64JSON string `json:"b64_json"`
		Seed    int64  `json:"seed"`
		Size    string `json:"size"`
	} `json:"data"`
	Size         string `json:"size"`
	OutputFormat string `json:"output_format"`
	Usage        struct {
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

// images is the images response the client got, and each image decoded.
func (r hdRun) images(t *testing.T) (hdImagesResponse, [][]byte) {
	t.Helper()
	require.Nil(t, r.apiErr)
	require.Equal(t, http.StatusOK, r.recorder.Code, r.recorder.Body.String())
	var response hdImagesResponse
	require.NoError(t, common.Unmarshal(r.recorder.Body.Bytes(), &response))
	var images [][]byte
	for _, item := range response.Data {
		data, err := base64.StdEncoding.DecodeString(item.B64JSON)
		require.NoError(t, err)
		images = append(images, data)
	}
	return response, images
}

// sizeOf is the size of image data in OpenAI's WIDTHxHEIGHT form.
func sizeOf(t *testing.T, data []byte) string {
	t.Helper()
	config, _, err := image.DecodeConfig(bytes.NewReader(data))
	require.NoError(t, err)
	return fmt.Sprintf("%dx%d", config.Width, config.Height)
}

// resetHD restores HD's timeouts and forgets its cooldowns after a test.
func resetHD(t *testing.T) {
	t.Helper()
	require.NoError(t, i18n.Init())
	service.InitHttpClient()
	savedTimeout, savedBudget, savedCooldown := enhanceTimeout, hdBudget, hdCooldown
	t.Cleanup(func() {
		enhanceTimeout, hdBudget, hdCooldown = savedTimeout, savedBudget, savedCooldown
		hdCannotPay.Clear()
	})
}

// A text-to-image request is enhanced image by image once NovelAI answered
// it: one img2img per image to /ai/generate-image, as JSON with the key and
// no Accept, at the HD canvas, the response reporting each image's real size
// and its base seed, at the base canvas's usage (HD costs the user nothing
// more), and the consume log naming the HD canvas. Any failure delivers the
// base image after one call and ends HD for the rest of the request; NovelAI's
// 402 also skips HD on the key for the cooldown, which a balance of the Anlas
// the refused enhance needed lifts. A client that leaves during an enhance
// gets nothing more and keeps the reservation.
func TestImagesResponseHD(t *testing.T) {
	resetHD(t)
	const prompt = `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"1216x832","seed":42`
	upstream, server := newHDUpstream(t)
	generate := func(t *testing.T, key, extra string) hdRun {
		t.Helper()
		return runHD(t, context.Background(), relaycommon.ChannelMeta{ChannelBaseUrl: server.URL, ApiKey: key}, "/v1/images/generations", prompt+extra+"}")
	}
	unavailable := []*common.Message{common.NewMessage("HD unavailable, delivered at the standard size")}
	fellBack := func(t *testing.T, run hdRun, reason string) {
		t.Helper()
		assert.Equal(t, unavailable, run.adaptor.ConsumeLogContent())
		diagnostics := run.info.ConversionDiagnostics()
		require.Len(t, diagnostics, 1)
		assert.Equal(t, "novelai_hd_fallback", diagnostics[0].Code)
		assert.Contains(t, diagnostics[0].Message, reason)
	}

	t.Run("an image enhanced at the same price", func(t *testing.T) {
		before := len(upstream.recorded())
		run := generate(t, "pst-hd-ok", "")

		calls := upstream.recorded()[before:]
		require.Len(t, calls, 2)
		enhance := calls[1]
		assert.Equal(t, "/ai/generate-image", enhance.path)
		assert.Equal(t, "application/json", enhance.contentType)
		assert.False(t, enhance.acceptSent)
		assert.Equal(t, "Bearer pst-hd-ok", enhance.authorization)
		assert.Equal(t, ActionImg2Img, enhance.body["action"])
		assert.Equal(t, [3]any{1856.0, 1280.0, 1.0}, [3]any{enhance.parameter("width"), enhance.parameter("height"), enhance.parameter("n_samples")})
		assert.Equal(t, float64(hdSeed(42)), enhance.parameter("seed"))
		response, images := run.images(t)
		assert.Equal(t, "1856x1280", response.Size)
		assert.Equal(t, "1856x1280", response.Data[0].Size)
		assert.Equal(t, hdPNG(1856, 1280, hdColor), images[0])
		assert.Equal(t, int64(42), response.Data[0].Seed, "the base seed, from which the enhance seed follows")
		assert.Equal(t, 1245, response.Usage.OutputTokens, "the 1216x832 image the request is priced at")
		assert.Equal(t, 1, run.info.SettledImageCount())
		assert.Equal(t, []*common.Message{common.NewMessage("HD {{size}}", map[string]any{"size": "1856x1280"})}, run.adaptor.ConsumeLogContent())
		assert.Empty(t, run.info.ConversionDiagnostics())
	})

	t.Run("an account without Anlas gets the standard image and a cooldown a balance lifts", func(t *testing.T) {
		const key = "pst-hd-402"
		upstream.enhance(hdAnswer(http.StatusPaymentRequired, "application/json", []byte(`{"statusCode":402,"message":"Insufficient Anlas"}`)))
		before := len(upstream.recorded())
		run := generate(t, key, "")

		assert.Len(t, upstream.recorded(), before+2)
		response, images := run.images(t)
		assert.Equal(t, "1216x832", response.Size)
		assert.Equal(t, "1216x832", response.Data[0].Size)
		assert.Equal(t, hdPNG(1216, 832, hdBaseColor(0)), images[0])
		assert.Equal(t, 1245, response.Usage.OutputTokens)
		fellBack(t, run, "NovelAI answered 402 (insufficient Anlas); 0 of 1 images enhanced at 1856x1280 (about 23 Anlas each); HD off for this key until ")
		refusal, refused := hdRefused(key)
		require.True(t, refused)
		assert.Equal(t, 23, refusal.needed, "the price at the default 28 steps")

		before = len(upstream.recorded())
		run = generate(t, key, "")
		assert.Len(t, upstream.recorded(), before+1, "no enhance while the key cannot pay")
		fellBack(t, run, "marked the key out of Anlas until")

		NoteAnlas(key, 5)
		before = len(upstream.recorded())
		generate(t, key, "")
		assert.Len(t, upstream.recorded(), before+1, "5 Anlas do not pay a 23-Anlas enhance")

		NoteAnlas(key, 23)
		before = len(upstream.recorded())
		run = generate(t, key, "")
		assert.Len(t, upstream.recorded(), before+2)
		response, _ = run.images(t)
		assert.Equal(t, "1856x1280", response.Size)
	})

	for _, tc := range []struct {
		name        string
		answer      func(http.ResponseWriter, *http.Request, hdCall)
		reason      string
		outputExtra string
	}{
		{"a 500", hdAnswer(http.StatusInternalServerError, "application/json", []byte(`{"statusCode":500,"message":"Error generating image"}`)), "NovelAI answered HTTP 500: Error generating image", ""},
		{"a 400 with a message", hdAnswer(http.StatusBadRequest, "application/json", []byte(`{"statusCode":400,"message":"bad canvas"}`)), "NovelAI answered HTTP 400: bad canvas", ""},
		{"a 200 that is not a zip", hdAnswer(http.StatusOK, "text/plain", []byte("not an image")), "NovelAI's answer held no image", ""},
		{"an answer at another size", hdAnswer(http.StatusOK, "application/zip", hdZip(hdPNG(1216, 832, hdColor))), "NovelAI's answer is 1216x832, not the HD canvas 1856x1280", ""},
		// A well-headed PNG that does not decode cannot become a JPEG.
		{"an HD image that does not render", hdAnswer(http.StatusOK, "application/zip", hdZip(pngHeader(1856, 1280, 8, 0))), "the HD image could not be rendered", `,"output_format":"jpeg"`},
	} {
		t.Run(tc.name+" delivers the standard images after one call", func(t *testing.T) {
			upstream.enhance(tc.answer)
			before := len(upstream.recorded())
			run := generate(t, "pst-hd-failed", `,"n":2`+tc.outputExtra)

			assert.Len(t, upstream.recorded(), before+2, "one enhance, never sent again, and none for the second image")
			response, images := run.images(t)
			assert.Equal(t, "1216x832", response.Size)
			require.Len(t, images, 2)
			for i, data := range images {
				assert.Equal(t, "1216x832", response.Data[i].Size)
				assert.Equal(t, "1216x832", sizeOf(t, data))
			}
			assert.Equal(t, 2, run.info.SettledImageCount())
			fellBack(t, run, tc.reason)
			_, refused := hdRefused("pst-hd-failed")
			assert.False(t, refused, "only a 402 starts the cooldown")
		})
	}

	t.Run("a base of another size than the canvas is not sent", func(t *testing.T) {
		upstream.mu.Lock()
		upstream.base = hdAnswer(http.StatusOK, "application/zip", hdZip(hdPNG(512, 512, hdBaseColor(0))))
		upstream.mu.Unlock()
		t.Cleanup(func() {
			upstream.mu.Lock()
			upstream.base = nil
			upstream.mu.Unlock()
		})
		before := len(upstream.recorded())
		run := generate(t, "pst-hd-resized", "")

		assert.Len(t, upstream.recorded(), before+1)
		_, images := run.images(t)
		assert.Equal(t, "512x512", sizeOf(t, images[0]))
		fellBack(t, run, "the base image is 512x512, not the canvas")
	})

	t.Run("the images after a refused one are standard", func(t *testing.T) {
		upstream.enhance(hdAnswered, hdAnswer(http.StatusPaymentRequired, "application/json", []byte(`{"statusCode":402,"message":"Not enough Anlas"}`)))
		before := len(upstream.recorded())
		run := generate(t, "pst-hd-mixed", `,"n":3`)

		calls := upstream.recorded()[before:]
		require.Len(t, calls, 3, "the base and two enhances, the third image untried")
		assert.Equal(t, [2]any{float64(hdSeed(42)), float64(hdSeed(43))}, [2]any{calls[1].parameter("seed"), calls[2].parameter("seed")})
		response, images := run.images(t)
		assert.Equal(t, "1856x1280", response.Size, "the first image's size")
		assert.Equal(t, []string{"1856x1280", "1216x832", "1216x832"}, []string{response.Data[0].Size, response.Data[1].Size, response.Data[2].Size})
		assert.Equal(t, hdPNG(1856, 1280, hdColor), images[0])
		assert.Equal(t, hdPNG(1216, 832, hdBaseColor(1)), images[1])
		assert.Equal(t, hdPNG(1216, 832, hdBaseColor(2)), images[2])
		assert.Equal(t, []int64{42, 43, 44}, []int64{response.Data[0].Seed, response.Data[1].Seed, response.Data[2].Seed})
		assert.Equal(t, 3*1245, response.Usage.OutputTokens)
		assert.Equal(t, 3, run.info.SettledImageCount())
		assert.Equal(t, []*common.Message{common.NewMessage("HD {{size}} for {{count}} of {{total}} images", map[string]any{"size": "1856x1280", "count": 1, "total": 3})}, run.adaptor.ConsumeLogContent())
	})

	t.Run("an enhance that takes too long", func(t *testing.T) {
		enhanceTimeout = 50 * time.Millisecond
		t.Cleanup(func() { enhanceTimeout = 60 * time.Second })
		upstream.enhance(func(w http.ResponseWriter, r *http.Request, call hdCall) {
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		})
		run := generate(t, "pst-hd-slow", "")

		_, images := run.images(t)
		assert.Equal(t, "1216x832", sizeOf(t, images[0]))
		fellBack(t, run, "the enhance call timed out after 0.05s")
	})

	t.Run("no enhance once the budget is used up", func(t *testing.T) {
		generation, apiErr := BuildGeneration(nil, GenerationIntent{Model: "nai-diffusion-4-5-full", Prompt: "1girl", Size: "1216x832", N: 2})
		require.Nil(t, apiErr)
		outbound, closer, err := relaycommon.NewOutboundJSONBody(mustMarshal(t, generation.Body))
		require.NoError(t, err)
		defer closer.Close()
		plan, reason := planHD(outbound, generation)
		require.NotNil(t, plan, reason)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", nil)
		info := &relaycommon.RelayInfo{RelayMode: relayconstant.RelayModeImagesGenerations, ChannelMeta: &relaycommon.ChannelMeta{
			ChannelType: constant.ChannelTypeNovelAI, ChannelBaseUrl: server.URL, ApiKey: "pst-hd-budget"}}
		e := &enhancer{c: c, info: info, adaptor: &Adaptor{generation: generation}, plan: plan, release: func() {}}
		before := len(upstream.recorded())
		hd, err := e.image(0, hdPNG(1216, 832, hdBaseColor(0)))
		require.NoError(t, err)
		require.NotNil(t, hd)

		e.started = e.started.Add(-hdBudget)
		hd, err = e.image(1, hdPNG(1216, 832, hdBaseColor(1)))
		require.NoError(t, err)
		assert.Nil(t, hd)
		assert.Len(t, upstream.recorded(), before+1, "no call for the second image")
		assert.Equal(t, "the HD budget of 120s was used up", e.stopped)
	})

	t.Run("a client gone when the images are written", func(t *testing.T) {
		run := runHD(t, context.Background(), relaycommon.ChannelMeta{ChannelBaseUrl: server.URL, ApiKey: "pst-hd-gone"}, "/v1/images/generations", prompt+"}", func(c *gin.Context) {
			c.Writer = &failingWriter{ResponseWriter: c.Writer}
		})

		require.Nil(t, run.apiErr)
		assert.Equal(t, relaycommon.StreamEndReasonClientGone, run.info.StreamStatus.EndReason)
		assert.Nil(t, run.info.BillingImageCount, "the reservation is billed")
		assert.Empty(t, run.adaptor.ConsumeLogContent(), "the log names no HD the client did not get")
	})

	t.Run("a client that leaves during the enhance", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var cancelled atomic.Bool
		upstream.enhance(func(w http.ResponseWriter, r *http.Request, call hdCall) {
			cancel()
			select {
			case <-r.Context().Done():
				cancelled.Store(true)
			case <-time.After(5 * time.Second):
			}
		})
		run := runHD(t, ctx, relaycommon.ChannelMeta{ChannelBaseUrl: server.URL, ApiKey: "pst-hd-left"}, "/v1/images/generations", prompt+"}")

		require.Nil(t, run.apiErr)
		assert.Zero(t, run.recorder.Body.Len(), "nothing is written")
		assert.Nil(t, run.info.BillingImageCount, "the reservation is billed")
		assert.Equal(t, run.adaptor.generation.Tokens.Usage(1), run.usage)
		require.NotNil(t, run.info.StreamStatus)
		assert.Equal(t, relaycommon.StreamEndReasonClientGone, run.info.StreamStatus.EndReason)
		assert.Empty(t, run.adaptor.ConsumeLogContent())
		assert.Eventually(t, cancelled.Load, 5*time.Second, time.Millisecond, "NovelAI's request was cancelled")
	})
}

// eventLog is a client that keeps what it was sent, so that a test can
// compare what the client had when NovelAI got a call.
type eventLog struct {
	gin.ResponseWriter
	mu      sync.Mutex
	written strings.Builder
}

func (w *eventLog) Write(data []byte) (int, error) {
	w.mu.Lock()
	w.written.Write(data)
	w.mu.Unlock()
	return w.ResponseWriter.Write(data)
}

func (w *eventLog) WriteString(data string) (int, error) {
	return w.Write([]byte(data))
}

func (w *eventLog) count(needle string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return strings.Count(w.written.String(), needle)
}

// counting is an enhance answer that records how often needle had reached
// the client when the enhance came, then answers with an HD image of fill.
func counting(log *eventLog, needle string, seen *[]int, mu *sync.Mutex, fill color.Color) func(http.ResponseWriter, *http.Request, hdCall) {
	return func(w http.ResponseWriter, _ *http.Request, call hdCall) {
		mu.Lock()
		*seen = append(*seen, log.count(needle))
		mu.Unlock()
		width, height := call.canvas()
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(hdZip(hdPNG(width, height, fill)))
	}
}

// An images stream with HD relays the base pass's previews as they come;
// once the base stream ended, every image is enhanced in sample order at
// /ai/generate-image (JSON, no Accept), and only then, the key free, do the
// completed events follow in sample order, each with its own size and seed,
// the usage on the last one. A base stream that broke, or a final that is
// no image, gets no HD and ends as today. A client that leaves during an
// enhance keeps the reservation, and a whole answer to a stream request is
// enhanced too.
func TestImagesStreamHD(t *testing.T) {
	resetHD(t)
	upstream, server := newHDUpstream(t)
	preview := base64.StdEncoding.EncodeToString(testImage(8, 8, solid(color.Gray{Y: 9})))
	final := func(sample int, data []byte) map[string]any {
		return map[string]any{"event_type": "final", "samp_ix": sample, "image": base64.StdEncoding.EncodeToString(data)}
	}
	answerWith := func(t *testing.T, contentType, body string) {
		upstream.mu.Lock()
		upstream.base = hdAnswer(http.StatusOK, contentType, []byte(body))
		upstream.mu.Unlock()
		t.Cleanup(func() {
			upstream.mu.Lock()
			upstream.base = nil
			upstream.mu.Unlock()
		})
	}
	meta := func(key string) relaycommon.ChannelMeta {
		return relaycommon.ChannelMeta{ChannelBaseUrl: server.URL, ApiKey: key}
	}
	const request = `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"512x512","n":2,"stream":true,"partial_images":2}`

	t.Run("previews first, then the images once every enhance answered", func(t *testing.T) {
		// The default 28 steps split in three: previews after steps 10 and 19.
		answerWith(t, "text/event-stream", sseEvents(t,
			map[string]any{"event_type": "intermediate", "samp_ix": 0, "step_ix": 9, "image": preview},
			map[string]any{"event_type": "intermediate", "samp_ix": 0, "step_ix": 18, "image": preview},
			final(0, hdPNG(512, 512, hdBaseColor(0))), final(1, hdPNG(512, 512, hdBaseColor(1)))))
		log := &eventLog{}
		var mu sync.Mutex
		var seen []int
		fills := []color.Color{hdColor, color.NRGBA{R: 30, G: 200, B: 240, A: 255}}
		upstream.enhance(counting(log, "event: image_generation.completed", &seen, &mu, fills[0]), counting(log, "event: image_generation.completed", &seen, &mu, fills[1]))
		before := len(upstream.recorded())
		run := runHD(t, context.Background(), meta("pst-hd-stream"), "/v1/images/generations", request[:len(request)-1]+`,"seed":100}`, func(c *gin.Context) {
			log.ResponseWriter = c.Writer
			c.Writer = log
		})

		require.Nil(t, run.apiErr)
		calls := upstream.recorded()[before:]
		require.Len(t, calls, 3)
		assert.Equal(t, generateImageStreamPath, calls[0].path)
		assert.Equal(t, "text/event-stream", calls[0].header.Get("Accept"))
		for i, call := range calls[1:] {
			assert.Equal(t, ActionImg2Img, call.body["action"])
			assert.Equal(t, generateImagePath, call.path, "enhance %d goes to the zip endpoint, whatever the base streamed", i)
			assert.False(t, call.acceptSent, "enhance %d asks for no event stream", i)
			assert.Equal(t, "application/json", call.contentType)
			assert.Equal(t, float64(hdSeed(int64(100+i))), call.parameter("seed"), "enhance %d is image %d's", i, i)
		}
		events := streamedEvents(t, run.recorder.Body.String())
		require.Len(t, events, 4)
		names := []string{events[0].name, events[1].name, events[2].name, events[3].name}
		assert.Equal(t, []string{"image_generation.partial_image", "image_generation.partial_image", "image_generation.completed", "image_generation.completed"}, names)
		assert.Equal(t, "8x8", events[0].data["size"], "a preview has its own size")
		for i, event := range events[2:] {
			assert.Equal(t, "768x768", event.data["size"])
			assert.Equal(t, float64(100+i), event.data["seed"], "image %d comes in sample order", i)
			data, err := base64.StdEncoding.DecodeString(event.data["b64_json"].(string))
			require.NoError(t, err)
			assert.Equal(t, hdPNG(768, 768, fills[i]), data, "image %d is its own enhance", i)
		}
		assert.Equal(t, float64(0), events[2].data["usage"].(map[string]any)["output_tokens"])
		assert.Equal(t, float64(2*323), events[3].data["usage"].(map[string]any)["output_tokens"], "the base canvas's usage of both images")
		mu.Lock()
		assert.Equal(t, []int{0, 0}, seen, "no image before every enhance answered")
		mu.Unlock()
		assert.Equal(t, 2, *run.info.BillingImageCount)
		assert.Equal(t, []*common.Message{common.NewMessage("HD {{size}}", map[string]any{"size": "768x768"})}, run.adaptor.ConsumeLogContent())
	})

	t.Run("a base stream that broke gets no HD", func(t *testing.T) {
		answerWith(t, "text/event-stream", sseEvents(t, final(0, hdPNG(512, 512, hdBaseColor(0))), map[string]any{"event_type": "error", "message": "Error generating image"}))
		before := len(upstream.recorded())
		run := runHD(t, context.Background(), meta("pst-hd-broken"), "/v1/images/generations", request)

		require.Nil(t, run.apiErr)
		assert.Len(t, upstream.recorded(), before+1)
		events := streamedEvents(t, run.recorder.Body.String())
		require.Len(t, events, 2)
		assert.Equal(t, "image_generation.completed", events[0].name)
		assert.Equal(t, "512x512", events[0].data["size"])
		assert.Contains(t, events[1].data["error"].(map[string]any)["message"], "Error generating image")
		assert.Equal(t, 1, *run.info.BillingImageCount)
		assert.Empty(t, run.adaptor.ConsumeLogContent(), "HD was not tried")
	})

	t.Run("a final that is no image ends the stream when it arrives", func(t *testing.T) {
		answerWith(t, "text/event-stream", sseEvents(t, final(0, []byte("not an image")), final(1, hdPNG(512, 512, hdBaseColor(1)))))
		before := len(upstream.recorded())
		run := runHD(t, context.Background(), meta("pst-hd-bad-final"), "/v1/images/generations", request)

		require.NotNil(t, run.apiErr)
		assert.Contains(t, run.apiErr.Error(), "a final event without an image")
		assert.Len(t, upstream.recorded(), before+1, "no enhance")
	})

	t.Run("a client that leaves during the enhance", func(t *testing.T) {
		answerWith(t, "text/event-stream", sseEvents(t, final(0, hdPNG(512, 512, hdBaseColor(0))), final(1, hdPNG(512, 512, hdBaseColor(1)))))
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		upstream.enhance(func(w http.ResponseWriter, r *http.Request, call hdCall) {
			cancel()
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		})
		before := len(upstream.recorded())
		run := runHD(t, ctx, meta("pst-hd-stream-left"), "/v1/images/generations", request)

		require.Nil(t, run.apiErr)
		assert.Len(t, upstream.recorded(), before+2)
		assert.Equal(t, relaycommon.StreamEndReasonClientGone, run.info.StreamStatus.EndReason)
		assert.Nil(t, run.info.BillingImageCount, "the reservation is billed")
		assert.Equal(t, 2, run.info.SettledImageCount())
		assert.Empty(t, run.adaptor.ConsumeLogContent())
	})

	t.Run("a whole answer to a stream request", func(t *testing.T) {
		run := runHD(t, context.Background(), meta("pst-hd-whole"), "/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"512x512","stream":true}`)

		require.Nil(t, run.apiErr)
		events := streamedEvents(t, run.recorder.Body.String())
		require.Len(t, events, 1)
		assert.Equal(t, "768x768", events[0].data["size"])
		assert.Equal(t, float64(323), events[0].data["usage"].(map[string]any)["output_tokens"])
		assert.True(t, run.info.PerformanceWholeOutput)
	})

	upscaleMeta := func(key string) relaycommon.ChannelMeta {
		return relaycommon.ChannelMeta{ChannelBaseUrl: server.URL, ApiKey: key, ChannelOtherSettings: upscaleOnly}
	}
	// countingUpscale records how often needle had reached the client when
	// an upscale came, then upscales.
	countingUpscale := func(log *eventLog, seen *[]int, mu *sync.Mutex) func(http.ResponseWriter, *http.Request, hdCall) {
		return func(w http.ResponseWriter, r *http.Request, call hdCall) {
			mu.Lock()
			*seen = append(*seen, log.count("event: image_generation.completed"))
			mu.Unlock()
			upscaleAnswered(w, r, call)
		}
	}

	t.Run("previews first, then the images once every upscale answered", func(t *testing.T) {
		answerWith(t, "text/event-stream", sseEvents(t,
			map[string]any{"event_type": "intermediate", "samp_ix": 0, "step_ix": 9, "image": preview},
			map[string]any{"event_type": "intermediate", "samp_ix": 0, "step_ix": 18, "image": preview},
			final(0, hdPNG(512, 512, hdBaseColor(0))), final(1, hdPNG(512, 512, hdBaseColor(1)))))
		log := &eventLog{}
		var mu sync.Mutex
		var seen []int
		upstream.upscale(countingUpscale(log, &seen, &mu), countingUpscale(log, &seen, &mu))
		run := runHD(t, context.Background(), upscaleMeta("pst-up-stream"), "/v1/images/generations", request, func(c *gin.Context) {
			log.ResponseWriter = c.Writer
			c.Writer = log
		})

		require.Nil(t, run.apiErr)
		events := streamedEvents(t, run.recorder.Body.String())
		require.Len(t, events, 4)
		assert.Equal(t, []string{"image_generation.partial_image", "image_generation.partial_image", "image_generation.completed", "image_generation.completed"},
			[]string{events[0].name, events[1].name, events[2].name, events[3].name})
		for i, event := range events[2:] {
			assert.Equal(t, "1024x1024", event.data["size"])
			data, err := base64.StdEncoding.DecodeString(event.data["b64_json"].(string))
			require.NoError(t, err)
			assert.Equal(t, hdPNG(1024, 1024, upscaleColor), data, "image %d", i)
		}
		assert.Equal(t, float64(0), events[2].data["usage"].(map[string]any)["output_tokens"])
		assert.Equal(t, float64(2*323), events[3].data["usage"].(map[string]any)["output_tokens"], "the base canvas's usage of both images")
		mu.Lock()
		assert.Equal(t, []int{0, 0}, seen, "no image before every upscale answered")
		mu.Unlock()
		assert.Equal(t, 2, *run.info.BillingImageCount)
		assert.Equal(t, []*common.Message{upscaleNote(upscaleApplied, 2)}, run.adaptor.ConsumeLogContent())
	})

	t.Run("a base stream that broke gets no upscale", func(t *testing.T) {
		answerWith(t, "text/event-stream", sseEvents(t, final(0, hdPNG(512, 512, hdBaseColor(0))), map[string]any{"event_type": "error", "message": "Error generating image"}))
		before := len(upstream.recorded())
		run := runHD(t, context.Background(), upscaleMeta("pst-up-broken"), "/v1/images/generations", request)

		require.Nil(t, run.apiErr)
		assert.Empty(t, upstream.upscaleCalls(before))
		events := streamedEvents(t, run.recorder.Body.String())
		require.Len(t, events, 2)
		assert.Equal(t, "512x512", events[0].data["size"])
		assert.Contains(t, events[1].data["error"].(map[string]any)["message"], "Error generating image")
		assert.Equal(t, 1, *run.info.BillingImageCount)
		assert.Equal(t, []*common.Message{upscaleNote(upscaleFailed, 1)}, run.adaptor.ConsumeLogContent())
	})

	t.Run("a V3 stream's whole answer is upscaled too", func(t *testing.T) {
		log := &eventLog{}
		var mu sync.Mutex
		var seen []int
		upstream.upscale(countingUpscale(log, &seen, &mu), countingUpscale(log, &seen, &mu))
		before := len(upstream.recorded())
		run := runHD(t, context.Background(), upscaleMeta("pst-up-v3"), "/v1/images/generations", `{"model":"nai-diffusion-3","prompt":"1girl","size":"512x512","n":2,"stream":true}`, func(c *gin.Context) {
			log.ResponseWriter = c.Writer
			c.Writer = log
		})

		require.Nil(t, run.apiErr)
		assert.Len(t, upstream.upscaleCalls(before), 2)
		mu.Lock()
		assert.Equal(t, []int{0, 0}, seen, "no image before every upscale answered")
		mu.Unlock()
		events := streamedEvents(t, run.recorder.Body.String())
		require.Len(t, events, 2)
		for _, event := range events {
			assert.Equal(t, "image_generation.completed", event.name)
			assert.Equal(t, "1024x1024", event.data["size"])
		}
		assert.Equal(t, []*common.Message{upscaleNote(upscaleApplied, 2)}, run.adaptor.ConsumeLogContent())
	})
}

// A chat gets HD as the images routes do: the Markdown images are the HD
// ones, a stream sends the images' chunks in sample order once every
// enhance answered, and the usage is the base canvas's. A refused enhance
// delivers the base PNG.
func TestChatResponseHD(t *testing.T) {
	resetHD(t)
	upstream, server := newHDUpstream(t)
	meta := func(key string) relaycommon.ChannelMeta {
		return relaycommon.ChannelMeta{ChannelBaseUrl: server.URL, ApiKey: key}
	}
	markdownSizes := func(t *testing.T, content string) []string {
		t.Helper()
		var sizes []string
		for _, part := range strings.Split(content, "![image](data:image/png;base64,")[1:] {
			encoded, _, ok := strings.Cut(part, ")")
			require.True(t, ok)
			data, err := base64.StdEncoding.DecodeString(encoded)
			require.NoError(t, err)
			sizes = append(sizes, sizeOf(t, data))
		}
		return sizes
	}
	const messages = `"model":"nai-diffusion-4-5-full","size":"512x512","messages":[{"role":"user","content":"1girl"}]`

	t.Run("one message of HD images", func(t *testing.T) {
		run := runHD(t, context.Background(), meta("pst-hd-chat"), "/v1/chat/completions", `{`+messages+`,"n":2}`)

		require.Nil(t, run.apiErr)
		var response dto.OpenAITextResponse
		require.NoError(t, common.Unmarshal(run.recorder.Body.Bytes(), &response))
		assert.Equal(t, []string{"768x768", "768x768"}, markdownSizes(t, response.Choices[0].Message.StringContent()))
		assert.Equal(t, 2*323, response.Usage.CompletionTokens)
		assert.Equal(t, []*common.Message{common.NewMessage("HD {{size}}", map[string]any{"size": "768x768"})}, run.adaptor.ConsumeLogContent())
	})

	t.Run("a stream sends the images once every one is enhanced", func(t *testing.T) {
		log := &eventLog{}
		var mu sync.Mutex
		var seen []int
		fills := []color.NRGBA{hdColor, {R: 30, G: 200, B: 240, A: 255}}
		upstream.enhance(counting(log, "![image]", &seen, &mu, fills[0]), counting(log, "![image]", &seen, &mu, fills[1]))
		run := runHD(t, context.Background(), meta("pst-hd-chat-stream"), "/v1/chat/completions", `{`+messages+`,"n":2,"stream":true}`, func(c *gin.Context) {
			log.ResponseWriter = c.Writer
			c.Writer = log
		})

		require.Nil(t, run.apiErr)
		events := streamedEvents(t, run.recorder.Body.String())
		require.Len(t, events, 6, "role, two images, stop, usage, [DONE]")
		delta := func(i int) map[string]any {
			return events[i].data["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any)
		}
		assert.Equal(t, "assistant", delta(0)["role"])
		for i := range 2 {
			content := delta(1 + i)["content"].(string)
			assert.Equal(t, []string{"768x768"}, markdownSizes(t, content))
			assert.Contains(t, content, base64.StdEncoding.EncodeToString(hdPNG(768, 768, fills[i])), "chunk %d is image %d's enhance", i, i)
		}
		assert.Equal(t, "stop", events[3].data["choices"].([]any)[0].(map[string]any)["finish_reason"])
		assert.Equal(t, float64(2*323), events[4].data["usage"].(map[string]any)["completion_tokens"])
		assert.Equal(t, true, events[5].data["[DONE]"])
		mu.Lock()
		assert.Equal(t, []int{0, 0}, seen, "no image before every enhance answered")
		mu.Unlock()
	})

	t.Run("a refused enhance delivers the standard PNG", func(t *testing.T) {
		upstream.enhance(hdAnswer(http.StatusPaymentRequired, "application/json", []byte(`{"statusCode":402,"message":"Insufficient Anlas"}`)))
		run := runHD(t, context.Background(), meta("pst-hd-chat-402"), "/v1/chat/completions", `{`+messages+`}`)

		require.Nil(t, run.apiErr)
		var response dto.OpenAITextResponse
		require.NoError(t, common.Unmarshal(run.recorder.Body.Bytes(), &response))
		assert.Equal(t, []string{"512x512"}, markdownSizes(t, response.Choices[0].Message.StringContent()))
		assert.Equal(t, []*common.Message{common.NewMessage("HD unavailable, delivered at the standard size")}, run.adaptor.ConsumeLogContent())
	})

	upscaleMeta := func(key string) relaycommon.ChannelMeta {
		return relaycommon.ChannelMeta{ChannelBaseUrl: server.URL, ApiKey: key, ChannelOtherSettings: upscaleOnly}
	}
	markdownImages := func(t *testing.T, content string) [][]byte {
		t.Helper()
		var images [][]byte
		for _, part := range strings.Split(content, "![image](data:image/png;base64,")[1:] {
			encoded, _, ok := strings.Cut(part, ")")
			require.True(t, ok)
			data, err := base64.StdEncoding.DecodeString(encoded)
			require.NoError(t, err)
			images = append(images, data)
		}
		return images
	}

	t.Run("one message of upscaled PNGs as NovelAI sent them", func(t *testing.T) {
		run := runHD(t, context.Background(), upscaleMeta("pst-up-chat"), "/v1/chat/completions", `{`+messages+`,"n":2}`)

		require.Nil(t, run.apiErr)
		var response dto.OpenAITextResponse
		require.NoError(t, common.Unmarshal(run.recorder.Body.Bytes(), &response))
		assert.Equal(t, [][]byte{hdPNG(1024, 1024, upscaleColor), hdPNG(1024, 1024, upscaleColor)}, markdownImages(t, response.Choices[0].Message.StringContent()))
		assert.Equal(t, 2*323, response.Usage.CompletionTokens, "the base canvas's usage")
		assert.Equal(t, []*common.Message{upscaleNote(upscaleApplied, 2)}, run.adaptor.ConsumeLogContent())
	})

	t.Run("a stream sends the image once upscaled", func(t *testing.T) {
		log := &eventLog{}
		var mu sync.Mutex
		var seen []int
		upstream.upscale(func(w http.ResponseWriter, r *http.Request, call hdCall) {
			mu.Lock()
			seen = append(seen, log.count("![image]"), log.count(`"role":"assistant"`))
			mu.Unlock()
			upscaleAnswered(w, r, call)
		})
		run := runHD(t, context.Background(), upscaleMeta("pst-up-chat-stream"), "/v1/chat/completions", `{`+messages+`,"stream":true}`, func(c *gin.Context) {
			log.ResponseWriter = c.Writer
			c.Writer = log
		})

		require.Nil(t, run.apiErr)
		events := streamedEvents(t, run.recorder.Body.String())
		require.Len(t, events, 5, "role, image, stop, usage, [DONE]")
		content := events[1].data["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any)["content"].(string)
		assert.Equal(t, [][]byte{hdPNG(1024, 1024, upscaleColor)}, markdownImages(t, content))
		assert.Equal(t, float64(323), events[3].data["usage"].(map[string]any)["completion_tokens"])
		mu.Lock()
		assert.Equal(t, []int{0, 1}, seen, "the role chunk, then the upscale, then the image")
		mu.Unlock()
	})
}

// On NovelAI's own host a request with HD keeps its key from the base send
// through the last enhance answer, as one job in the key's queue: another
// request waits behind both passes, and n images are one base call and n
// enhances in order on the same key. The key is free once NovelAI's last
// answer arrived, before the client got anything; after a failed enhance;
// after a base answer the relay does not take (any status but 200, a 202
// included, so a retry on the key does not wait behind its own attempt); and
// when the client leaves. An enhance NovelAI refuses for the account (a 429)
// marks the key as a refused base pass does; one it refuses for want of
// Anlas (a 402) does not, as the key still generates.
func TestAdaptorHoldsTheSlotAcrossHD(t *testing.T) {
	resetGenerationQueue(t)
	resetHD(t)
	upstream, server := newHDUpstream(t)
	official := func(key string, limit int) relaycommon.ChannelMeta {
		return relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeNovelAI, ChannelBaseUrl: "http://image.novelai.net", ApiKey: key,
			ChannelSetting: dto.ChannelSettings{Proxy: server.URL}, ChannelOtherSettings: dto.ChannelOtherSettings{NovelAIQueueLimit: &limit}}
	}
	const request = `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"512x512","seed":7`
	runs := make(chan hdRun, 2)
	send := func(key string, limit int, extra string) {
		go func() {
			runs <- runHD(t, context.Background(), official(key, limit), "/v1/images/generations", request+extra+"}")
		}()
	}
	awaitRun := func(t *testing.T) hdRun {
		t.Helper()
		select {
		case run := <-runs:
			return run
		case <-time.After(5 * time.Second):
			require.FailNow(t, "the request did not end")
			return hdRun{}
		}
	}
	gate := func(entered chan<- struct{}, open <-chan struct{}) func(http.ResponseWriter, *http.Request, hdCall) {
		return func(w http.ResponseWriter, r *http.Request, call hdCall) {
			entered <- struct{}{}
			<-open
			hdAnswered(w, r, call)
		}
	}

	t.Run("a request waits behind both passes of the one before", func(t *testing.T) {
		const key = "pst-hd-hold"
		entered, open := make(chan struct{}, 1), make(chan struct{})
		// A failed check must not leave the enhance waiting: the server
		// would never close.
		release := sync.OnceFunc(func() { close(open) })
		t.Cleanup(release)
		upstream.enhance(gate(entered, open))
		before := len(upstream.recorded())
		send(key, 1, "")
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "the enhance never came")
		}
		assert.False(t, keyIsFree(key), "the key is held during the enhance")
		probe := official(key, 0)
		apiErr := rejectedAtOnce(t, &relaycommon.RelayInfo{ChannelMeta: &probe})
		assert.Equal(t, http.StatusTooManyRequests, apiErr.StatusCode, "another request finds the key busy")
		send(key, 1, "")
		require.Eventually(t, func() bool { return waitingFor(key) == 1 }, 5*time.Second, time.Millisecond)

		release()
		for range 2 {
			run := awaitRun(t)
			require.NoError(t, run.err)
			response, _ := run.images(t)
			assert.Equal(t, "768x768", response.Size)
		}
		calls := upstream.recorded()[before:]
		require.Len(t, calls, 4)
		assert.Equal(t, []any{ActionGenerate, ActionImg2Img, ActionGenerate, ActionImg2Img}, []any{calls[0].body["action"], calls[1].body["action"], calls[2].body["action"], calls[3].body["action"]},
			"the second request reached NovelAI after the first one's enhance answered")
		assert.True(t, keyIsFree(key))
	})

	t.Run("n images are one base and n enhances in order on the key", func(t *testing.T) {
		before := len(upstream.recorded())
		send("pst-hd-batch", 0, `,"n":2`)
		run := awaitRun(t)
		require.NoError(t, run.err)

		calls := upstream.recorded()[before:]
		require.Len(t, calls, 3)
		assert.Equal(t, []any{ActionGenerate, ActionImg2Img, ActionImg2Img}, []any{calls[0].body["action"], calls[1].body["action"], calls[2].body["action"]})
		assert.Equal(t, []any{float64(hdSeed(7)), float64(hdSeed(8))}, []any{calls[1].parameter("seed"), calls[2].parameter("seed")})
		for _, call := range calls {
			assert.Equal(t, "Bearer pst-hd-batch", call.authorization)
		}
	})

	t.Run("the key is free once NovelAI's last answer arrived", func(t *testing.T) {
		const key = "pst-hd-stalled"
		// A client that reads nothing: the response write waits.
		client := &stalledClient{entered: make(chan struct{}), unblock: make(chan struct{})}
		go func() {
			runs <- runHD(t, context.Background(), official(key, 0), "/v1/images/generations", request+"}", func(c *gin.Context) {
				client.ResponseWriter = c.Writer
				c.Writer = client
			})
		}()
		select {
		case <-client.entered:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "the relay never wrote to its client")
		}
		assert.True(t, keyIsFree(key), "free while the client has read nothing")
		close(client.unblock)
		awaitRun(t)
	})

	t.Run("a failed enhance frees the key", func(t *testing.T) {
		upstream.enhance(hdAnswer(http.StatusInternalServerError, "application/json", []byte(`{"statusCode":500,"message":"Error generating image"}`)))
		send("pst-hd-free-failed", 0, `,"n":2`)
		run := awaitRun(t)
		require.NoError(t, run.err)
		assert.True(t, keyIsFree("pst-hd-free-failed"))
	})

	t.Run("a key HD skips for its 402 is free once the base answer ended", func(t *testing.T) {
		const key = "pst-hd-cooling"
		now := time.Now()
		hdCannotPay.Store(sha256.Sum256([]byte(key)), anlasRefusal{at: now, until: now.Add(time.Minute), needed: 5})
		generation, apiErr := BuildGeneration(nil, GenerationIntent{Model: "nai-diffusion-4-5-full", Prompt: "1girl", Size: "512x512", N: 1, Quality: "hd"})
		require.Nil(t, apiErr)
		outbound, closer, err := relaycommon.NewOutboundJSONBody(mustMarshal(t, generation.Body))
		require.NoError(t, err)
		defer closer.Close()
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", nil)
		meta := official(key, 0)
		info := &relaycommon.RelayInfo{RelayMode: relayconstant.RelayModeImagesGenerations, RelayFormat: types.RelayFormatOpenAIImage, ChannelMeta: &meta}
		adaptor := &Adaptor{generation: generation, output: ImageOutput{ResponseFormat: "b64_json", OutputFormat: formatPNG}}
		resp, err := adaptor.DoRequest(c, info, outbound)
		require.NoError(t, err)

		// The relay has not taken the answer yet.
		assert.Eventually(t, func() bool { return keyIsFree(key) }, 5*time.Second, time.Millisecond, "as without HD")
		_, apiErr = adaptor.DoResponse(c, resp.(*http.Response), info)
		require.Nil(t, apiErr)
		assert.Contains(t, recorder.Body.String(), `"size":"512x512"`)
		assert.Equal(t, []*common.Message{common.NewMessage("HD unavailable, delivered at the standard size")}, adaptor.ConsumeLogContent())
	})

	for _, tc := range []struct {
		status int
		marked bool
	}{{http.StatusTooManyRequests, true}, {http.StatusPaymentRequired, false}} {
		t.Run(fmt.Sprintf("an enhance refused with %d", tc.status), func(t *testing.T) {
			key := fmt.Sprintf("pst-hd-refused-%d", tc.status)
			upstream.enhance(hdAnswer(tc.status, "application/json", []byte(fmt.Sprintf(`{"statusCode":%d,"message":"refused"}`, tc.status))))
			send(key, 0, "")
			run := awaitRun(t)
			response, _ := run.images(t)
			assert.Equal(t, "512x512", response.Size, "the base is delivered")
			generationLinesMu.Lock()
			_, refused := generationRefused[sha256.Sum256([]byte(key))]
			generationLinesMu.Unlock()
			assert.Equal(t, tc.marked, refused)
		})
	}

	for _, status := range []int{http.StatusInternalServerError, http.StatusAccepted} {
		t.Run(fmt.Sprintf("a %d base frees the key at once", status), func(t *testing.T) {
			key := fmt.Sprintf("pst-hd-base-%d", status)
			upstream.mu.Lock()
			upstream.base = hdAnswer(status, "application/json", []byte(`{"statusCode":500,"message":"Error generating image"}`))
			upstream.mu.Unlock()
			t.Cleanup(func() {
				upstream.mu.Lock()
				upstream.base = nil
				upstream.mu.Unlock()
			})
			run := runHD(t, context.Background(), official(key, 0), "/v1/images/generations", request+"}")
			require.NoError(t, run.err)
			assert.Equal(t, status, run.resp.StatusCode)
			// The retry, on the same key and client request: a held key would
			// fail it with a 429 at once.
			resp, err := run.adaptor.DoRequest(run.c, run.info, strings.NewReader(`{}`))
			require.NoError(t, err, "the attempt left the key free")
			require.NoError(t, resp.(*http.Response).Body.Close())
		})
	}

	t.Run("a client that leaves mid-HD frees the key", func(t *testing.T) {
		const key = "pst-hd-free-left"
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		upstream.enhance(func(w http.ResponseWriter, r *http.Request, call hdCall) {
			cancel()
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		})
		run := runHD(t, ctx, official(key, 0), "/v1/images/generations", request+"}")
		require.NoError(t, run.err)
		assert.Eventually(t, func() bool { return keyIsFree(key) }, 5*time.Second, time.Millisecond)
	})
}

// An enhance's preparation takes its memory of imageWork, exactly the
// formula's weight for the decode, the flattened base, the resize's columns,
// the canvas and its encoding, and waits while other work holds it: past the
// HD budget the image is delivered without a call.
func TestEnhanceBoundsImageWork(t *testing.T) {
	resetHD(t)
	upstream, server := newHDUpstream(t)
	// A 512x512 base (an RGB PNG decodes at 4 bytes a pixel) to 768x768.
	const w, h, width, height = 512, 512, 768, 768
	weight := int64(4*w*h + 4*w*h + 4*width*(h+3*height))
	for _, tc := range []struct {
		name     string
		held     int64
		budget   time.Duration
		enhanced bool
	}{
		{"one byte short", imageWorkBudget - weight + 1, 200 * time.Millisecond, false},
		{"just enough", imageWorkBudget - weight, time.Minute, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hdBudget = tc.budget
			require.True(t, imageWork.TryAcquire(tc.held))
			defer imageWork.Release(tc.held)
			before := len(upstream.recorded())
			run := runHD(t, context.Background(), relaycommon.ChannelMeta{ChannelBaseUrl: server.URL, ApiKey: "pst-hd-work"}, "/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"512x512"}`)

			response, _ := run.images(t)
			if tc.enhanced {
				assert.Len(t, upstream.recorded(), before+2)
				assert.Equal(t, "768x768", response.Size)
				return
			}
			assert.Len(t, upstream.recorded(), before+1, "no call without the memory")
			assert.Equal(t, "512x512", response.Size)
			assert.Equal(t, "the image work did not start in time", run.info.ConversionDiagnostics()[0].Message[:len("the image work did not start in time")])
		})
	}
}

// resetUpscale restores the upscale's limits after a test, and retries a 429
// at once.
func resetUpscale(t *testing.T) {
	t.Helper()
	resetHD(t)
	savedTimeout, savedDelays, savedLimit := upscaleTimeout, upscaleRetryDelays, responseLimit
	upscaleRetryDelays = []time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() {
		upscaleTimeout, upscaleRetryDelays, responseLimit = savedTimeout, savedDelays, savedLimit
	})
}

// upscaleOnly is a channel with the upscale on and HD off.
var upscaleOnly = dto.ChannelOtherSettings{NovelAIUpscaleEnabled: true, NovelAIHDDisabled: true}

// upscaleNote is the consume log's note of count images with outcome.
func upscaleNote(outcome upscaleOutcome, count int) *common.Message {
	return common.NewMessage(upscaleNoteKeys[outcome], map[string]any{"count": count})
}

// NovelAI prices an upscale by the pixels sent, Opus included: 1 Anlas up to
// 1 MP, then 2, 3 and 4 up to 3 MP. A 402 at a price stops the request's
// images that cost as much.
func TestUpscaleAnlas(t *testing.T) {
	for pixels, anlas := range map[int]int{
		1: 1, 1_048_576: 1, 1_048_577: 2, 1_747_627: 2, 1_747_628: 3, 2_446_678: 3, 2_446_679: 4, 3_145_728: 4,
	} {
		assert.Equal(t, anlas, upscaleAnlas(pixels), pixels)
	}
}

// The upscale is off unless the channel turns it on, on every OpenAI-format
// route: text-to-image, img2img (an edit without a mask, or the extension
// image), chat with or without an image, V3 and JPEG output included. A
// request turns it off with upscale false (at the top level, in extra_fields
// or extra_body, or in parameters, which wins), never on past the channel;
// NovelAI never receives the key, which counts no token. A masked edit, a
// transparent background and WebP output are excluded as a whole, and
// anything but a boolean is a final 400.
func TestUpscaleEligibility(t *testing.T) {
	require.NoError(t, i18n.Init())
	source := "data:image/png;base64," + base64.StdEncoding.EncodeToString(testImage(64, 64, solid(color.White)))
	on, off := dto.ChannelOtherSettings{NovelAIUpscaleEnabled: true}, dto.ChannelOtherSettings{}
	const generations, edits, chat = "/v1/images/generations", "/v1/images/edits", "/v1/chat/completions"
	cat := func(extra string) string {
		return `{"model":"nai-diffusion-4-5-full","prompt":"a cat","seed":1` + extra + `}`
	}
	chatCat := func(extra string) string {
		return `{"model":"nai-diffusion-4-5-full","messages":[{"role":"user","content":"a cat"}]` + extra + `}`
	}
	for _, tc := range []struct {
		name, path, body string
		settings         dto.ChannelOtherSettings
		upscale          bool
		excluded         string
	}{
		{"off by default", generations, cat(""), off, false, ""},
		{"on", generations, cat(""), on, true, ""},
		{"upscale true where the channel has it off", generations, cat(`,"upscale":true`), off, false, ""},
		{"parameters.upscale true where the channel has it off", generations, cat(`,"parameters":{"upscale":true}`), off, false, ""},
		{"upscale false at the top level", generations, cat(`,"upscale":false`), on, false, ""},
		{"upscale false in extra_fields", generations, cat(`,"extra_fields":{"upscale":false}`), on, false, ""},
		{"upscale false in parameters", generations, cat(`,"parameters":{"upscale":false}`), on, false, ""},
		{"parameters.upscale false over a top-level true", generations, cat(`,"upscale":true,"parameters":{"upscale":false}`), on, false, ""},
		{"upscale null", generations, cat(`,"upscale":null`), on, true, ""},
		{"img2img with the extension image", generations, cat(`,"image":"` + source + `"`), on, true, ""},
		{"an edit without a mask", edits, cat(`,"image":"` + source + `"`), on, true, ""},
		{"JPEG output", generations, cat(`,"output_format":"jpeg"`), on, true, ""},
		{"V3", generations, `{"model":"nai-diffusion-3","prompt":"a cat"}`, on, true, ""},
		{"a masked edit", edits, cat(`,"image":"` + source + `","mask":"` + source + `"`), on, true, "a masked edit"},
		{"a transparent background", generations, `{"model":"nai-diffusion-5-full","prompt":"a cat","background":"transparent"}`, on, true, "a transparent background"},
		{"WebP output", generations, cat(`,"output_format":"webp"`), on, true, "WebP output"},
		{"WebP asked of NovelAI", generations, cat(`,"parameters":{"image_format":"webp"}`), on, true, "WebP output"},
		{"a chat", chat, chatCat(""), on, true, ""},
		{"a chat on a channel that has it off", chat, chatCat(""), off, false, ""},
		{"a chat with upscale false in extra_body", chat, chatCat(`,"extra_body":{"upscale":false}`), on, false, ""},
		{"a chat with an image", chat, `{"model":"nai-diffusion-4-5-full","messages":[{"role":"user","content":[{"type":"text","text":"a cat"},{"type":"image_url","image_url":{"url":"` + source + `"}}]}]}`, on, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			generation, parameters, apiErr := convertRequest(t, tc.path, tc.body, tc.settings)
			require.Nil(t, apiErr)
			assert.Equal(t, tc.upscale, generation.Upscale)
			assert.Equal(t, tc.excluded, generation.UpscaleExcluded)
			assert.Equal(t, tc.upscale && tc.excluded == "", generation.UpscalePlanned())
			assert.NotContains(t, parameters, "upscale", "NovelAI never gets the relay's upscale")
			assert.NotContains(t, generation.Body, "upscale")
		})
	}
	t.Run("the key counts no token", func(t *testing.T) {
		with, _, apiErr := convertRequest(t, generations, cat(`,"upscale":false,"parameters":{"upscale":false}`), on)
		require.Nil(t, apiErr)
		without, _, apiErr := convertRequest(t, generations, cat(""), on)
		require.Nil(t, apiErr)
		assert.Equal(t, without.Tokens, with.Tokens)
	})
	t.Run("an upscale that is not a boolean is a final 400", func(t *testing.T) {
		for _, body := range []string{cat(`,"upscale":"no"`), cat(`,"parameters":{"upscale":1}`)} {
			_, _, apiErr := convertRequest(t, generations, body, on)
			require.NotNil(t, apiErr, body)
			assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)
			assert.True(t, types.IsSkipRetryError(apiErr))
			assert.Equal(t, i18n.Translate("", i18n.MsgNovelAIFieldInvalid, map[string]any{"Field": "upscale"}), apiErr.Error())
		}
	})
}

// The upscale of an image is one JSON POST to the channel's base URL +
// /ai/upscale: exactly {"image":...,"model":"nai-diffusion-5-curated",
// "declared_blur_sigma":0}, the image as NovelAI returned it, with the key
// as a Bearer token, a browser's User-Agent, no Accept, and the channel's
// header override. A forwarder base URL gets the same path.
func TestUpscaleRequest(t *testing.T) {
	resetGenerationQueue(t)
	resetUpscale(t)
	upstream, server := newHDUpstream(t)
	// NovelAI's PNGs carry their generation's metadata in text chunks,
	// which an image encoded again would lose.
	plain := hdPNG(512, 512, hdBaseColor(0))
	text := append([]byte("tEXt"), "Comment\x00{\"request_type\":\"GenerateRequest\"}"...)
	chunk := binary.BigEndian.AppendUint32(nil, uint32(len(text)-4))
	chunk = binary.BigEndian.AppendUint32(append(chunk, text...), crc32.ChecksumIEEE(text))
	base := slices.Concat(plain[:33], chunk, plain[33:])
	upstream.answerBase(t, hdAnswer(http.StatusOK, "application/zip", hdZip(base)))
	const request = `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"512x512"}`

	t.Run("on NovelAI's host", func(t *testing.T) {
		meta := relaycommon.ChannelMeta{ChannelBaseUrl: "http://image.novelai.net", ApiKey: "pst-up-request",
			ChannelSetting: dto.ChannelSettings{Proxy: server.URL}, ChannelOtherSettings: upscaleOnly,
			HeadersOverride: map[string]any{"X-Test": "{api_key}"}}
		before := len(upstream.recorded())
		run := runHD(t, context.Background(), meta, "/v1/images/generations", request)

		calls := upstream.recorded()[before:]
		require.Len(t, calls, 2)
		call := calls[1]
		assert.Equal(t, [3]string{http.MethodPost, "image.novelai.net", "/ai/upscale"}, [3]string{call.method, call.host, call.path})
		assert.Equal(t, `{"image":"`+base64.StdEncoding.EncodeToString(base)+`","model":"nai-diffusion-5-curated","declared_blur_sigma":0}`, string(call.raw),
			"the image NovelAI made, not encoded again")
		assert.Equal(t, "Bearer pst-up-request", call.authorization)
		assert.Equal(t, "application/json", call.contentType)
		assert.False(t, call.acceptSent)
		assert.Equal(t, upscaleUserAgent, call.header.Get("User-Agent"))
		assert.Equal(t, "pst-up-request", call.header.Get("X-Test"))
		response, images := run.images(t)
		assert.Equal(t, "1024x1024", response.Size)
		assert.Equal(t, "1024x1024", response.Data[0].Size)
		assert.Equal(t, hdPNG(1024, 1024, upscaleColor), images[0])
		assert.Equal(t, []*common.Message{upscaleNote(upscaleApplied, 1)}, run.adaptor.ConsumeLogContent())
	})

	t.Run("a forwarder base URL", func(t *testing.T) {
		meta := relaycommon.ChannelMeta{ChannelBaseUrl: server.URL + "/x/", ApiKey: "pst-up-forwarder", ChannelOtherSettings: upscaleOnly,
			HeadersOverride: map[string]any{"User-Agent": "forwarder-client"}}
		before := len(upstream.recorded())
		runHD(t, context.Background(), meta, "/v1/images/generations", request)

		calls := upstream.upscaleCalls(before)
		require.Len(t, calls, 1)
		assert.Equal(t, "/x/ai/upscale", calls[0].path)
		assert.Equal(t, "forwarder-client", calls[0].header.Get("User-Agent"), "the override wins")
	})
}

// Each image's upscale settles on its own: an answer of twice the image's
// size (of it rounded down to multiples of 16 too), as a zip, a bare PNG or
// JSON, replaces it; anything else delivers the image as it was, the
// response reporting each image's real size and the first one's as size, at
// the base canvas's usage and count whatever happened. NovelAI's 402 stops
// the images that cost as much, a 429 is sent again twice, a failure the
// next image would repeat (401, 404, 5xx, a timeout) stops the rest, and a
// redirect is not followed. An image over the limits, or not a PNG, is not
// sent. With the channel's upscale off nothing is sent or noted.
func TestUpscaleOutcomes(t *testing.T) {
	resetUpscale(t)
	upstream, server := newHDUpstream(t)
	redirected := atomic.Int32{}
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirected.Add(1) }))
	t.Cleanup(elsewhere.Close)
	upscaled := func(width, height int) []byte { return hdPNG(width, height, upscaleColor) }
	failure := func(status int, message string) func(http.ResponseWriter, *http.Request, hdCall) {
		return hdAnswer(status, "application/json", []byte(fmt.Sprintf(`{"statusCode":%d,"message":%q}`, status, message)))
	}
	noise := testImage(1024, 1024, func(x, y int) color.Color {
		v := uint32(x*7919+y*104729) * 2654435761
		return color.NRGBA{R: uint8(v >> 24), G: uint8(v >> 16), B: uint8(v >> 8), A: 255}
	})
	webpPixel, err := base64.StdEncoding.DecodeString("UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA==")
	require.NoError(t, err)
	const usage = 323 // a 512x512 image
	for _, tc := range []struct {
		name     string
		n        int
		settings *dto.ChannelOtherSettings
		base     [][]byte
		answers  []func(http.ResponseWriter, *http.Request, hdCall)
		limit    int
		sizes    []string
		// reported are the sizes the response names when they are not the
		// images' own: an image not upscaled has the generation's.
		reported []string
		calls    int
		notes    []*common.Message
	}{
		{name: "both upscaled", n: 2, sizes: []string{"1024x1024", "1024x1024"}, calls: 2, notes: []*common.Message{upscaleNote(upscaleApplied, 2)}},
		{name: "a bare PNG", n: 1, answers: []func(http.ResponseWriter, *http.Request, hdCall){hdAnswer(http.StatusOK, "image/png", upscaled(1024, 1024))},
			sizes: []string{"1024x1024"}, calls: 1, notes: []*common.Message{upscaleNote(upscaleApplied, 1)}},
		{name: "JSON", n: 1, answers: []func(http.ResponseWriter, *http.Request, hdCall){hdAnswer(http.StatusOK, "application/json",
			[]byte(`{"images":[{"image":"`+base64.StdEncoding.EncodeToString(upscaled(1024, 1024))+`"}]}`))},
			sizes: []string{"1024x1024"}, calls: 1, notes: []*common.Message{upscaleNote(upscaleApplied, 1)}},
		{name: "twice the image rounded down to multiples of 16", n: 1, base: [][]byte{hdPNG(520, 520, hdBaseColor(0))},
			answers: []func(http.ResponseWriter, *http.Request, hdCall){hdAnswer(http.StatusOK, "application/zip", hdZip(upscaled(1024, 1024)))},
			sizes:   []string{"1024x1024"}, calls: 1, notes: []*common.Message{upscaleNote(upscaleApplied, 1)}},
		{name: "an answer at the same size", n: 1, answers: []func(http.ResponseWriter, *http.Request, hdCall){hdAnswer(http.StatusOK, "application/zip", hdZip(upscaled(512, 512)))},
			sizes: []string{"512x512"}, calls: 1, notes: []*common.Message{upscaleNote(upscaleFailed, 1)}},
		{name: "an answer at 4x", n: 1, answers: []func(http.ResponseWriter, *http.Request, hdCall){hdAnswer(http.StatusOK, "application/zip", hdZip(upscaled(2048, 2048)))},
			sizes: []string{"512x512"}, calls: 1, notes: []*common.Message{upscaleNote(upscaleFailed, 1)}},
		{name: "one upscaled and one refused: the size is the first one's", n: 2, answers: []func(http.ResponseWriter, *http.Request, hdCall){upscaleAnswered, failure(http.StatusBadRequest, "bad image")},
			sizes: []string{"1024x1024", "512x512"}, calls: 2, notes: []*common.Message{upscaleNote(upscaleApplied, 1), upscaleNote(upscaleFailed, 1)}},
		{name: "a 402 stops the images that cost as much", n: 2, answers: []func(http.ResponseWriter, *http.Request, hdCall){failure(http.StatusPaymentRequired, "Insufficient Anlas")},
			sizes: []string{"512x512", "512x512"}, calls: 1, notes: []*common.Message{upscaleNote(upscaleNoAnlas, 2)}},
		{name: "a cheaper image after a 402 is sent", n: 2, base: [][]byte{hdPNG(1536, 1536, hdBaseColor(0)), hdPNG(512, 512, hdBaseColor(1))},
			answers: []func(http.ResponseWriter, *http.Request, hdCall){failure(http.StatusPaymentRequired, "Insufficient Anlas")},
			sizes:   []string{"1536x1536", "1024x1024"}, reported: []string{"512x512", "1024x1024"}, calls: 2, notes: []*common.Message{upscaleNote(upscaleApplied, 1), upscaleNote(upscaleNoAnlas, 1)}},
		{name: "a 400 refuses only its image", n: 2, answers: []func(http.ResponseWriter, *http.Request, hdCall){failure(http.StatusBadRequest, "bad image"), failure(http.StatusBadRequest, "bad image")},
			sizes: []string{"512x512", "512x512"}, calls: 2, notes: []*common.Message{upscaleNote(upscaleFailed, 2)}},
		{name: "a 401 stops the rest", n: 2, answers: []func(http.ResponseWriter, *http.Request, hdCall){failure(http.StatusUnauthorized, "Invalid token")},
			sizes: []string{"512x512", "512x512"}, calls: 1, notes: []*common.Message{upscaleNote(upscaleFailed, 2)}},
		{name: "a 404 stops the rest", n: 2, answers: []func(http.ResponseWriter, *http.Request, hdCall){failure(http.StatusNotFound, "Cannot POST /ai/upscale")},
			sizes: []string{"512x512", "512x512"}, calls: 1, notes: []*common.Message{upscaleNote(upscaleFailed, 2)}},
		{name: "a 503 stops the rest and is not sent again", n: 2, answers: []func(http.ResponseWriter, *http.Request, hdCall){failure(http.StatusServiceUnavailable, "down")},
			sizes: []string{"512x512", "512x512"}, calls: 1, notes: []*common.Message{upscaleNote(upscaleFailed, 2)}},
		{name: "a 429 is sent again", n: 1, answers: []func(http.ResponseWriter, *http.Request, hdCall){failure(http.StatusTooManyRequests, "Concurrent generation is locked")},
			sizes: []string{"1024x1024"}, calls: 2, notes: []*common.Message{upscaleNote(upscaleApplied, 1)}},
		{name: "a 429 three times fails", n: 1, answers: []func(http.ResponseWriter, *http.Request, hdCall){
			failure(http.StatusTooManyRequests, "locked"), failure(http.StatusTooManyRequests, "locked"), failure(http.StatusTooManyRequests, "locked")},
			sizes: []string{"512x512"}, calls: 3, notes: []*common.Message{upscaleNote(upscaleFailed, 1)}},
		{name: "a redirect is not followed", n: 1, answers: []func(http.ResponseWriter, *http.Request, hdCall){func(w http.ResponseWriter, r *http.Request, _ hdCall) {
			http.Redirect(w, r, elsewhere.URL+"/ai/upscale", http.StatusFound)
		}}, sizes: []string{"512x512"}, calls: 1, notes: []*common.Message{upscaleNote(upscaleFailed, 1)}},
		{name: "a 200 that is no image", n: 1, answers: []func(http.ResponseWriter, *http.Request, hdCall){hdAnswer(http.StatusOK, "text/plain", []byte("not an image"))},
			sizes: []string{"512x512"}, calls: 1, notes: []*common.Message{upscaleNote(upscaleFailed, 1)}},
		{name: "a zip without an image", n: 1, answers: []func(http.ResponseWriter, *http.Request, hdCall){hdAnswer(http.StatusOK, "application/zip", hdZip([]byte("text")))},
			sizes: []string{"512x512"}, calls: 1, notes: []*common.Message{upscaleNote(upscaleFailed, 1)}},
		{name: "an answer past the response limit", n: 1, limit: 256 << 10, answers: []func(http.ResponseWriter, *http.Request, hdCall){hdAnswer(http.StatusOK, "image/png", noise)},
			sizes: []string{"512x512"}, calls: 1, notes: []*common.Message{upscaleNote(upscaleFailed, 1)}},
		{name: "an image over 2048 a side is not sent", n: 1, base: [][]byte{hdPNG(2112, 1472, hdBaseColor(0))},
			sizes: []string{"2112x1472"}, reported: []string{"512x512"}, notes: []*common.Message{upscaleNote(upscaleNotApplicable, 1)}},
		{name: "an image over 3,145,728 pixels is not sent", n: 1, base: [][]byte{hdPNG(1792, 1792, hdBaseColor(0))},
			sizes: []string{"1792x1792"}, reported: []string{"512x512"}, notes: []*common.Message{upscaleNote(upscaleNotApplicable, 1)}},
		{name: "an image that is not a PNG is not sent", n: 1, base: [][]byte{webpPixel},
			sizes: []string{"1x1"}, reported: []string{"512x512"}, notes: []*common.Message{upscaleNote(upscaleNotApplicable, 1)}},
		{name: "the channel's upscale off", n: 2, settings: &dto.ChannelOtherSettings{NovelAIHDDisabled: true}, sizes: []string{"512x512", "512x512"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.base != nil {
				upstream.answerBase(t, hdAnswer(http.StatusOK, "application/zip", hdZip(tc.base...)))
			}
			if tc.limit > 0 {
				saved := responseLimit
				responseLimit = tc.limit
				t.Cleanup(func() { responseLimit = saved })
			}
			upstream.upscale(tc.answers...)
			t.Cleanup(func() {
				upstream.mu.Lock()
				upstream.upscales = nil
				upstream.mu.Unlock()
			})
			settings := upscaleOnly
			if tc.settings != nil {
				settings = *tc.settings
			}
			before := len(upstream.recorded())
			run := runHD(t, context.Background(), relaycommon.ChannelMeta{ChannelBaseUrl: server.URL, ApiKey: "pst-up-outcomes", ChannelOtherSettings: settings},
				"/v1/images/generations", fmt.Sprintf(`{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"512x512","n":%d}`, tc.n))

			assert.Len(t, upstream.upscaleCalls(before), tc.calls)
			response, images := run.images(t)
			require.Len(t, images, len(tc.sizes))
			reported := tc.sizes
			if tc.reported != nil {
				reported = tc.reported
			}
			for i, data := range images {
				assert.Equal(t, tc.sizes[i], sizeOf(t, data), "image %d", i)
				assert.Equal(t, reported[i], response.Data[i].Size, "image %d", i)
				if tc.sizes[i] == "1024x1024" {
					assert.Equal(t, upscaled(1024, 1024), data, "image %d is NovelAI's upscale as it came", i)
				}
			}
			assert.Equal(t, reported[0], response.Size)
			assert.Equal(t, tc.n*usage, response.Usage.OutputTokens, "the base canvas's usage")
			assert.Equal(t, tc.n, run.info.SettledImageCount())
			assert.Equal(t, tc.notes, run.adaptor.ConsumeLogContent())
			assert.Zero(t, redirected.Load())
		})
	}

	t.Run("an upscale that takes too long stops the rest", func(t *testing.T) {
		upscaleTimeout = 50 * time.Millisecond
		upstream.upscale(func(w http.ResponseWriter, r *http.Request, _ hdCall) {
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		})
		before := len(upstream.recorded())
		run := runHD(t, context.Background(), relaycommon.ChannelMeta{ChannelBaseUrl: server.URL, ApiKey: "pst-up-slow", ChannelOtherSettings: upscaleOnly},
			"/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"512x512","n":2}`)

		assert.Len(t, upstream.upscaleCalls(before), 1)
		_, images := run.images(t)
		assert.Equal(t, []string{"512x512", "512x512"}, []string{sizeOf(t, images[0]), sizeOf(t, images[1])})
		assert.Equal(t, []*common.Message{upscaleNote(upscaleFailed, 2)}, run.adaptor.ConsumeLogContent())
	})

	for _, n := range []int{1, 2} {
		t.Run(fmt.Sprintf("a client that leaves during an upscale of %d images gets nothing more", n), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var cancelled atomic.Bool
			upstream.upscale(func(w http.ResponseWriter, r *http.Request, _ hdCall) {
				cancel()
				select {
				case <-r.Context().Done():
					cancelled.Store(true)
				case <-time.After(5 * time.Second):
				}
			})
			before := len(upstream.recorded())
			run := runHD(t, ctx, relaycommon.ChannelMeta{ChannelBaseUrl: server.URL, ApiKey: "pst-up-left", ChannelOtherSettings: upscaleOnly},
				"/v1/images/generations", fmt.Sprintf(`{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"512x512","n":%d}`, n))

			require.Nil(t, run.apiErr)
			assert.Len(t, upstream.upscaleCalls(before), 1, "no later image is sent")
			assert.Zero(t, run.recorder.Body.Len(), "nothing is written")
			assert.Nil(t, run.info.BillingImageCount, "the reservation is billed")
			assert.Equal(t, run.adaptor.generation.Tokens.Usage(n), run.usage)
			require.NotNil(t, run.info.StreamStatus)
			assert.Equal(t, relaycommon.StreamEndReasonClientGone, run.info.StreamStatus.EndReason)
			assert.Empty(t, run.adaptor.ConsumeLogContent())
			assert.Eventually(t, cancelled.Load, 5*time.Second, time.Millisecond, "NovelAI's request was cancelled")
		})
	}
}

// A request the upscale excludes as a whole sends nothing to the upscaler,
// and the consume log counts its images as not applicable; a request that
// opts out is not noted at all.
func TestUpscaleExclusionsAreNoted(t *testing.T) {
	resetUpscale(t)
	upstream, server := newHDUpstream(t)
	meta := relaycommon.ChannelMeta{ChannelBaseUrl: server.URL, ApiKey: "pst-up-excluded", ChannelOtherSettings: dto.ChannelOtherSettings{NovelAIUpscaleEnabled: true}}
	for _, tc := range []struct {
		name, body string
		notes      []*common.Message
		calls      int
	}{
		// HD still runs for WebP output.
		{"WebP output", `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"512x512","n":2,"output_format":"webp","parameters":{"image_format":"webp"}}`,
			[]*common.Message{common.NewMessage("HD {{size}}", map[string]any{"size": "768x768"}), upscaleNote(upscaleNotApplicable, 2)}, 3},
		{"a transparent background", `{"model":"nai-diffusion-5-full","prompt":"1girl","size":"512x512","background":"transparent"}`,
			[]*common.Message{upscaleNote(upscaleNotApplicable, 1)}, 1},
		{"upscale false", `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"512x512","upscale":false,"hd":false}`, nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(upstream.recorded())
			run := runHD(t, context.Background(), meta, "/v1/images/generations", tc.body)

			require.Nil(t, run.apiErr)
			require.Equal(t, http.StatusOK, run.recorder.Code, run.recorder.Body.String())
			assert.Len(t, upstream.recorded(), before+tc.calls)
			assert.Empty(t, upstream.upscaleCalls(before))
			assert.Equal(t, tc.notes, run.adaptor.ConsumeLogContent())
		})
	}
}

// With HD and the upscale both on, each pass falls back to the image before
// it: an upscale after a refused enhance enlarges the base, and an upscaled
// image that cannot be rendered leaves the HD image, not the base. The
// consume log names what the client got: an image the upscale enlarged was
// not delivered at the standard size.
func TestHDAndTheUpscaleFallBackToTheImageBefore(t *testing.T) {
	resetUpscale(t)
	upstream, server := newHDUpstream(t)
	refused := hdAnswer(http.StatusPaymentRequired, "application/json", []byte(`{"statusCode":402,"message":"Insufficient Anlas"}`))
	for _, tc := range []struct {
		name, key, output string
		enhance, upscale  func(http.ResponseWriter, *http.Request, hdCall)
		size, format      string
		notes             []*common.Message
	}{
		{name: "the base upscaled after a refused enhance", key: "pst-both-hd-refused", enhance: refused, size: "1024x1024", format: formatPNG,
			notes: []*common.Message{common.NewMessage("HD unavailable"), upscaleNote(upscaleApplied, 1)}},
		{name: "the base after a refused enhance and a failed upscale", key: "pst-both-none", enhance: refused,
			upscale: hdAnswer(http.StatusBadRequest, "application/json", []byte(`{"statusCode":400,"message":"bad image"}`)), size: "512x512", format: formatPNG,
			notes: []*common.Message{common.NewMessage("HD unavailable, delivered at the standard size"), upscaleNote(upscaleFailed, 1)}},
		{name: "the HD image when the upscaled one does not render", key: "pst-both-render", output: formatJPEG,
			upscale: func(w http.ResponseWriter, _ *http.Request, call hdCall) {
				width, height := call.upscaleInput()
				w.Header().Set("Content-Type", "application/zip")
				_, _ = w.Write(hdZip(pngHeader(2*width, 2*height, 8, 0)))
			}, size: "768x768", format: formatJPEG,
			notes: []*common.Message{common.NewMessage("HD {{size}}", map[string]any{"size": "768x768"}), upscaleNote(upscaleFailed, 1)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.enhance != nil {
				upstream.enhance(tc.enhance)
			}
			if tc.upscale != nil {
				upstream.upscale(tc.upscale)
			}
			body := `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"512x512"`
			if tc.output != "" {
				body += `,"output_format":"` + tc.output + `"`
			}
			run := runHD(t, context.Background(), relaycommon.ChannelMeta{ChannelBaseUrl: server.URL, ApiKey: tc.key, ChannelOtherSettings: dto.ChannelOtherSettings{NovelAIUpscaleEnabled: true}},
				"/v1/images/generations", body+"}")

			response, images := run.images(t)
			require.Len(t, images, 1)
			assert.Equal(t, tc.size, sizeOf(t, images[0]))
			assert.Equal(t, tc.format, SniffImageFormat(images[0]))
			assert.Equal(t, tc.size, response.Data[0].Size)
			assert.Equal(t, tc.size, response.Size)
			assert.Equal(t, 323, response.Usage.OutputTokens, "the base canvas's usage")
			assert.Equal(t, tc.notes, run.adaptor.ConsumeLogContent())
		})
	}
}

// On NovelAI's own host the upscale is the request's next generation on its
// key: the key stays held from the base send through the last upscale
// answer, so another request waits behind it, and with HD each image is
// enhanced and then upscaled, in sample order, on the same key. The key is
// free once NovelAI's last answer arrived, before the client got anything,
// and at once after a base answer the relay does not take; on a stream, the
// key is free before the first image is written. An upscale NovelAI refuses
// for the account (a 429 that lasts) marks the key; one it refuses for want
// of Anlas (a 402) does not, so an idle key whose account cannot pay for
// upscales still takes the next request. A key HD skips for its 402 still
// gets the upscale.
func TestAdaptorHoldsTheKeyThroughTheUpscale(t *testing.T) {
	resetGenerationQueue(t)
	resetUpscale(t)
	upstream, server := newHDUpstream(t)
	official := func(key string, limit int, settings dto.ChannelOtherSettings) relaycommon.ChannelMeta {
		settings.NovelAIQueueLimit = &limit
		return relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeNovelAI, ChannelBaseUrl: "http://image.novelai.net", ApiKey: key,
			ChannelSetting: dto.ChannelSettings{Proxy: server.URL}, ChannelOtherSettings: settings}
	}
	const request = `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"512x512","seed":7`
	runs := make(chan hdRun, 2)
	send := func(meta relaycommon.ChannelMeta, extra string) {
		go func() {
			runs <- runHD(t, context.Background(), meta, "/v1/images/generations", request+extra+"}")
		}()
	}
	awaitRun := func(t *testing.T) hdRun {
		t.Helper()
		select {
		case run := <-runs:
			return run
		case <-time.After(time.Minute):
			require.FailNow(t, "the request did not end")
			return hdRun{}
		}
	}
	kinds := func(calls []hdCall) []string {
		var kinds []string
		for _, call := range calls {
			switch {
			case call.upscale():
				width, height := call.upscaleInput()
				kinds = append(kinds, fmt.Sprintf("upscale %dx%d", width, height))
			default:
				kinds = append(kinds, fmt.Sprint(call.body["action"]))
			}
		}
		return kinds
	}

	t.Run("a request waits behind the upscale of the one before", func(t *testing.T) {
		const key = "pst-up-hold"
		entered, open := make(chan struct{}, 1), make(chan struct{})
		release := sync.OnceFunc(func() { close(open) })
		t.Cleanup(release)
		upstream.upscale(func(w http.ResponseWriter, r *http.Request, call hdCall) {
			entered <- struct{}{}
			<-open
			upscaleAnswered(w, r, call)
		})
		before := len(upstream.recorded())
		send(official(key, 1, upscaleOnly), "")
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "the upscale never came")
		}
		assert.False(t, keyIsFree(key), "the key is held during the upscale")
		send(official(key, 1, upscaleOnly), "")
		require.Eventually(t, func() bool { return waitingFor(key) == 1 }, 5*time.Second, time.Millisecond)
		assert.Len(t, upstream.recorded(), before+2, "the second request has not reached NovelAI")

		release()
		for range 2 {
			run := awaitRun(t)
			require.NoError(t, run.err)
			response, _ := run.images(t)
			assert.Equal(t, "1024x1024", response.Size)
		}
		assert.Equal(t, []string{ActionGenerate, "upscale 512x512", ActionGenerate, "upscale 512x512"}, kinds(upstream.recorded()[before:]))
		assert.True(t, keyIsFree(key))
	})

	t.Run("with HD each image is enhanced, then upscaled, on the key", func(t *testing.T) {
		before := len(upstream.recorded())
		send(official("pst-up-hd", 0, dto.ChannelOtherSettings{NovelAIUpscaleEnabled: true}), `,"n":2`)
		run := awaitRun(t)
		require.NoError(t, run.err)

		calls := upstream.recorded()[before:]
		assert.Equal(t, []string{ActionGenerate, ActionImg2Img, "upscale 768x768", ActionImg2Img, "upscale 768x768"}, kinds(calls))
		assert.Equal(t, []any{float64(hdSeed(7)), float64(hdSeed(8))}, []any{calls[1].parameter("seed"), calls[3].parameter("seed")})
		for _, call := range calls {
			assert.Equal(t, "Bearer pst-up-hd", call.authorization)
		}
		response, images := run.images(t)
		assert.Equal(t, "1536x1536", response.Size)
		for i, data := range images {
			assert.Equal(t, hdPNG(1536, 1536, upscaleColor), data, "image %d is the upscale of its HD image", i)
			assert.Equal(t, "1536x1536", response.Data[i].Size)
		}
		assert.Equal(t, 2*323, response.Usage.OutputTokens, "the base canvas's usage")
		assert.Equal(t, []*common.Message{common.NewMessage("HD {{size}}", map[string]any{"size": "768x768"}), upscaleNote(upscaleApplied, 2)}, run.adaptor.ConsumeLogContent())
		assert.True(t, keyIsFree("pst-up-hd"))
	})

	t.Run("a key HD skips for its 402 is upscaled and held", func(t *testing.T) {
		const key = "pst-up-hd-cooling"
		now := time.Now()
		hdCannotPay.Store(sha256.Sum256([]byte(key)), anlasRefusal{at: now, until: now.Add(time.Minute), needed: 5})
		entered, open := make(chan struct{}, 1), make(chan struct{})
		release := sync.OnceFunc(func() { close(open) })
		t.Cleanup(release)
		upstream.upscale(func(w http.ResponseWriter, r *http.Request, call hdCall) {
			entered <- struct{}{}
			<-open
			upscaleAnswered(w, r, call)
		})
		before := len(upstream.recorded())
		send(official(key, 0, dto.ChannelOtherSettings{NovelAIUpscaleEnabled: true}), "")
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "the upscale never came")
		}
		assert.False(t, keyIsFree(key))
		release()
		run := awaitRun(t)
		require.NoError(t, run.err)
		assert.Equal(t, []string{ActionGenerate, "upscale 512x512"}, kinds(upstream.recorded()[before:]))
		response, _ := run.images(t)
		assert.Equal(t, "1024x1024", response.Size)
	})

	t.Run("the key is free once the last upscale answered", func(t *testing.T) {
		const key = "pst-up-stalled"
		client := &stalledClient{entered: make(chan struct{}), unblock: make(chan struct{})}
		go func() {
			runs <- runHD(t, context.Background(), official(key, 0, upscaleOnly), "/v1/images/generations", request+`,"n":2}`, func(c *gin.Context) {
				client.ResponseWriter = c.Writer
				c.Writer = client
			})
		}()
		select {
		case <-client.entered:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "the relay never wrote to its client")
		}
		assert.True(t, keyIsFree(key), "free while the client has read nothing")
		close(client.unblock)
		awaitRun(t)
	})

	t.Run("a base stream that broke frees the key before its images are written", func(t *testing.T) {
		const key = "pst-up-broken-stalled"
		upstream.answerBase(t, hdAnswer(http.StatusOK, "text/event-stream", []byte(sseEvents(t,
			map[string]any{"event_type": "final", "samp_ix": 0, "image": base64.StdEncoding.EncodeToString(hdPNG(512, 512, hdBaseColor(0)))},
			map[string]any{"event_type": "error", "message": "Error generating image"}))))
		client := &stalledClient{entered: make(chan struct{}), unblock: make(chan struct{})}
		go func() {
			runs <- runHD(t, context.Background(), official(key, 0, upscaleOnly), "/v1/images/generations", request+`,"n":2,"stream":true}`, func(c *gin.Context) {
				client.ResponseWriter = c.Writer
				c.Writer = client
			})
		}()
		select {
		case <-client.entered:
		case <-time.After(time.Minute):
			require.FailNow(t, "the relay never wrote to its client")
		}
		assert.True(t, keyIsFree(key), "free while the client has read nothing")
		close(client.unblock)
		run := awaitRun(t)
		require.Nil(t, run.apiErr)
		assert.Equal(t, 1, *run.info.BillingImageCount)
	})

	t.Run("the key is free while the last image waits to render", func(t *testing.T) {
		const key = "pst-up-render-wait"
		require.True(t, imageWork.TryAcquire(imageWorkBudget))
		releaseWork := sync.OnceFunc(func() { imageWork.Release(imageWorkBudget) })
		t.Cleanup(releaseWork)
		before := len(upstream.recorded())
		send(official(key, 0, upscaleOnly), `,"output_format":"jpeg"`)
		require.Eventually(t, func() bool { return len(upstream.upscaleCalls(before)) == 1 }, time.Minute, time.Millisecond)
		assert.Eventually(t, func() bool { return keyIsFree(key) }, 5*time.Second, time.Millisecond, "free while the JPEG waits for its memory")
		releaseWork()
		run := awaitRun(t)
		require.NoError(t, run.err)
		response, images := run.images(t)
		assert.Equal(t, "1024x1024", response.Size)
		assert.Equal(t, formatJPEG, SniffImageFormat(images[0]))
	})

	t.Run("an upscale refused with 429 marks the key", func(t *testing.T) {
		const key = "pst-up-refused"
		locked := hdAnswer(http.StatusTooManyRequests, "application/json", []byte(`{"statusCode":429,"message":"Concurrent generation is locked"}`))
		upstream.upscale(locked, locked, locked)
		send(official(key, 0, upscaleOnly), "")
		awaitRun(t)
		generationLinesMu.Lock()
		_, refused := generationRefused[sha256.Sum256([]byte(key))]
		generationLinesMu.Unlock()
		assert.True(t, refused)
	})

	t.Run("an upscale refused with 402 leaves the idle key first in line", func(t *testing.T) {
		const key, other = "pst-up-poor", "pst-up-busy"
		upstream.upscale(hdAnswer(http.StatusPaymentRequired, "application/json", []byte(`{"statusCode":402,"message":"Insufficient Anlas"}`)))
		send(official(key, 10, upscaleOnly), "")
		run := awaitRun(t)
		response, _ := run.images(t)
		assert.Equal(t, "512x512", response.Size, "the base is delivered")
		generationLinesMu.Lock()
		_, refused := generationRefused[sha256.Sum256([]byte(key))]
		generationLinesMu.Unlock()
		assert.False(t, refused)

		free := occupy(t, other, 9)
		defer free()
		ticket, err := enterGenerationLine([]generationKey{{index: 0, key: key}, {index: 1, key: other}}, nil, 1, constant.MultiKeyModePolling, 10)
		require.NoError(t, err)
		if ticket.waiter == nil {
			releaseGenerationKey(ticket.id)
		} else {
			left, leave := context.WithCancel(context.Background())
			leave()
			_, _ = ticket.wait(left, time.Now().Add(generationMaxWait))
		}
		assert.Equal(t, 0, ticket.key.index, "the idle key takes the request, not place %d behind the other key", ticket.position)
	})

	t.Run("a stream's key is free before its first image is written", func(t *testing.T) {
		const key = "pst-up-stream-stalled"
		upstream.answerBase(t, hdAnswer(http.StatusOK, "text/event-stream", []byte(sseEvents(t,
			map[string]any{"event_type": "final", "samp_ix": 0, "image": base64.StdEncoding.EncodeToString(hdPNG(512, 512, hdBaseColor(0)))},
			map[string]any{"event_type": "final", "samp_ix": 1, "image": base64.StdEncoding.EncodeToString(hdPNG(512, 512, hdBaseColor(1)))}))))
		client := &stalledClient{entered: make(chan struct{}), unblock: make(chan struct{})}
		unblock := sync.OnceFunc(func() { close(client.unblock) })
		t.Cleanup(unblock)
		before := len(upstream.recorded())
		go func() {
			runs <- runHD(t, context.Background(), official(key, 0, dto.ChannelOtherSettings{NovelAIUpscaleEnabled: true}), "/v1/images/generations", request+`,"n":2,"stream":true}`, func(c *gin.Context) {
				client.ResponseWriter = c.Writer
				c.Writer = client
			})
		}()
		select {
		case <-client.entered:
		case <-time.After(time.Minute):
			require.FailNow(t, "the relay never wrote to its client")
		}
		assert.True(t, keyIsFree(key), "free while the client has read nothing")
		assert.Equal(t, []string{ActionGenerate, ActionImg2Img, "upscale 768x768", ActionImg2Img, "upscale 768x768"}, kinds(upstream.recorded()[before:]),
			"both images went through HD and the upscale before the first write")
		unblock()
		run := awaitRun(t)
		require.Nil(t, run.apiErr)
		events := streamedEvents(t, run.recorder.Body.String())
		require.Len(t, events, 2)
		for i, event := range events {
			assert.Equal(t, "1536x1536", event.data["size"], "image %d", i)
		}
	})

	t.Run("a 500 base frees the key at once", func(t *testing.T) {
		const key = "pst-up-base-500"
		upstream.answerBase(t, hdAnswer(http.StatusInternalServerError, "application/json", []byte(`{"statusCode":500,"message":"Error generating image"}`)))
		run := runHD(t, context.Background(), official(key, 0, upscaleOnly), "/v1/images/generations", request+"}")
		require.NoError(t, run.err)
		assert.Equal(t, http.StatusInternalServerError, run.resp.StatusCode)
		// The retry, on the same key and client request: a held key would
		// fail it with a 429 at once.
		resp, err := run.adaptor.DoRequest(run.c, run.info, strings.NewReader(`{}`))
		require.NoError(t, err, "the attempt left the key free")
		require.NoError(t, resp.(*http.Response).Body.Close())
	})
}

// An upscaled PNG goes to a PNG client (and chat) exactly as NovelAI sent
// it: nothing decodes it, so a header without pixels arrives as it is. A JPEG
// client's upscaled image is decoded within readImageHeader's limits and the
// memory imageWork has, or delivered as the image before it when it cannot
// be: a header without pixels, or a 16-bit PNG past the decode limit.
func TestRenderUpscaledImages(t *testing.T) {
	resetUpscale(t)
	upstream, server := newHDUpstream(t)
	meta := relaycommon.ChannelMeta{ChannelBaseUrl: server.URL, ApiKey: "pst-up-render", ChannelOtherSettings: upscaleOnly}
	headerOnly := pngHeader(1024, 1024, 8, 0)
	for _, tc := range []struct {
		name, output string
		base         []byte
		answer       []byte
		size         string
		passedOn     []byte
		outcome      upscaleOutcome
	}{
		{"a PNG client gets the upscale undecoded", "png", nil, headerOnly, "1024x1024", headerOnly, upscaleApplied},
		{"a JPEG client gets the image before an upscale that does not decode", "jpeg", nil, headerOnly, "512x512", nil, upscaleFailed},
		{"a JPEG client gets the image before an upscale past the decode limit", "jpeg", hdPNG(2048, 1536, hdBaseColor(0)), pngHeader(4096, 3072, 16, 0), "2048x1536", nil, upscaleFailed},
		{"a JPEG client gets the upscale as a JPEG", "jpeg", nil, hdPNG(1024, 1024, upscaleColor), "1024x1024", nil, upscaleApplied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.base != nil {
				upstream.answerBase(t, hdAnswer(http.StatusOK, "application/zip", hdZip(tc.base)))
			}
			upstream.upscale(hdAnswer(http.StatusOK, "application/zip", hdZip(tc.answer)))
			run := runHD(t, context.Background(), meta, "/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"512x512","output_format":"`+tc.output+`"}`)

			response, images := run.images(t)
			require.Len(t, images, 1)
			if tc.passedOn != nil {
				assert.Equal(t, tc.passedOn, images[0])
			} else {
				assert.Equal(t, formatJPEG, SniffImageFormat(images[0]))
				assert.Equal(t, tc.size, sizeOf(t, images[0]))
			}
			assert.Equal(t, tc.output, response.OutputFormat)
			assert.Equal(t, []*common.Message{upscaleNote(tc.outcome, 1)}, run.adaptor.ConsumeLogContent())
		})
	}

	t.Run("a JPEG rendering waits for its memory of imageWork", func(t *testing.T) {
		upscaledImage := hdPNG(1024, 1024, upscaleColor)
		header, err := readImageHeader(upscaledImage)
		require.NoError(t, err)
		weight := header.bytes + 4*1024*1024
		for _, tc := range []struct {
			name     string
			held     int64
			rendered bool
		}{
			{"one byte short", imageWorkBudget - weight + 1, false},
			{"just enough", imageWorkBudget - weight, true},
		} {
			require.True(t, imageWork.TryAcquire(tc.held))
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			rendered, format, err := renderUpscaled(ctx, upscaledImage, formatJPEG, 90)
			cancel()
			imageWork.Release(tc.held)
			if tc.rendered {
				require.NoError(t, err, tc.name)
				assert.Equal(t, formatJPEG, format)
				assert.Equal(t, "1024x1024", sizeOf(t, rendered))
				continue
			}
			assert.ErrorIs(t, err, context.DeadlineExceeded, tc.name)
		}
	})
}

// A response takes the memory it needs to hand over its upscaled images,
// four times their bytes, of upscaleDelivery once the key is free, before
// anything is written: a non-stream response before it builds its JSON, a
// stream before its first completed event. A client that leaves during the
// wait gets nothing more and keeps the reservation. The memory is free again
// once the response was written.
func TestUpscaleDeliveryTakesItsMemory(t *testing.T) {
	resetUpscale(t)
	upstream, server := newHDUpstream(t)
	meta := relaycommon.ChannelMeta{ChannelBaseUrl: server.URL, ApiKey: "pst-up-delivery", ChannelOtherSettings: upscaleOnly}
	weight := 4 * int64(len(hdPNG(1024, 1024, upscaleColor)))
	// run sends body while held of the memory is taken, from a client that
	// leaves after timeout.
	run := func(t *testing.T, held int64, timeout time.Duration, body string) hdRun {
		t.Helper()
		require.True(t, upscaleDelivery.TryAcquire(held))
		defer upscaleDelivery.Release(held)
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		return runHD(t, ctx, meta, "/v1/images/generations", body)
	}
	const images = `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"512x512"`

	t.Run("a response waits for its memory", func(t *testing.T) {
		result := run(t, upscaleDeliveryBudget-weight+1, time.Second, images+`}`)
		require.Nil(t, result.apiErr)
		assert.Zero(t, result.recorder.Body.Len(), "nothing is written")
		assert.Equal(t, relaycommon.StreamEndReasonClientGone, result.info.StreamStatus.EndReason)
		assert.Nil(t, result.info.BillingImageCount, "the reservation is billed")
		assert.Empty(t, result.adaptor.ConsumeLogContent())
	})

	t.Run("a response with its memory", func(t *testing.T) {
		result := run(t, upscaleDeliveryBudget-weight, time.Minute, images+`}`)
		response, _ := result.images(t)
		assert.Equal(t, "1024x1024", response.Size)
		assert.True(t, upscaleDelivery.TryAcquire(upscaleDeliveryBudget), "the memory is free again")
		upscaleDelivery.Release(upscaleDeliveryBudget)
	})

	stream := func(t *testing.T) {
		upstream.answerBase(t, hdAnswer(http.StatusOK, "text/event-stream", []byte(sseEvents(t,
			map[string]any{"event_type": "final", "samp_ix": 0, "image": base64.StdEncoding.EncodeToString(hdPNG(512, 512, hdBaseColor(0)))},
			map[string]any{"event_type": "final", "samp_ix": 1, "image": base64.StdEncoding.EncodeToString(hdPNG(512, 512, hdBaseColor(1)))}))))
	}

	t.Run("a stream waits for the memory of all its images", func(t *testing.T) {
		stream(t)
		result := run(t, upscaleDeliveryBudget-2*weight+1, time.Second, images+`,"n":2,"stream":true}`)
		require.Nil(t, result.apiErr)
		assert.Empty(t, streamedEvents(t, result.recorder.Body.String()), "no image goes out before the memory of both is free")
		assert.Equal(t, relaycommon.StreamEndReasonClientGone, result.info.StreamStatus.EndReason)
		assert.Nil(t, result.info.BillingImageCount)
	})

	t.Run("a stream with its memory", func(t *testing.T) {
		stream(t)
		result := run(t, upscaleDeliveryBudget-2*weight, time.Minute, images+`,"n":2,"stream":true}`)
		require.Nil(t, result.apiErr)
		events := streamedEvents(t, result.recorder.Body.String())
		require.Len(t, events, 2)
		assert.Equal(t, "1024x1024", events[1].data["size"])
		assert.Equal(t, 2, *result.info.BillingImageCount)
		assert.True(t, upscaleDelivery.TryAcquire(upscaleDeliveryBudget), "the memory is free again")
		upscaleDelivery.Release(upscaleDeliveryBudget)
	})
}

// HD's budget is the enhance work's: the time an upscale between two
// enhances takes does not count, so a slow upscaler does not cost the next
// image its HD.
func TestHDBudgetLeavesOutTheUpscales(t *testing.T) {
	resetUpscale(t)
	upstream, server := newHDUpstream(t)
	// The first upscale outlasts the whole budget; the enhance work of the
	// small images takes far less.
	hdBudget = 3 * time.Second
	upstream.upscale(func(w http.ResponseWriter, r *http.Request, call hdCall) {
		select {
		case <-r.Context().Done():
		case <-time.After(hdBudget + 500*time.Millisecond):
		}
		upscaleAnswered(w, r, call)
	})
	before := len(upstream.recorded())
	run := runHD(t, context.Background(), relaycommon.ChannelMeta{ChannelBaseUrl: server.URL, ApiKey: "pst-up-budget", ChannelOtherSettings: dto.ChannelOtherSettings{NovelAIUpscaleEnabled: true}},
		"/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"256x256","n":2}`)

	var enhances int
	for _, call := range upstream.recorded()[before:] {
		if call.body["action"] == ActionImg2Img {
			enhances++
		}
	}
	assert.Equal(t, 2, enhances, "the second image is enhanced after the slow upscale of the first")
	response, _ := run.images(t)
	assert.Equal(t, []string{"768x768", "768x768"}, []string{response.Data[0].Size, response.Data[1].Size})
}

// resetFree restores the free fallback's cooldown and retry delays after a
// test, sends a 429 again at once meanwhile, and forgets every key it marked
// out of Anlas.
func resetFree(t *testing.T) {
	t.Helper()
	resetHD(t)
	savedCooldown, savedDelays := freeCooldown, freeRetryDelays
	freeRetryDelays = []time.Duration{0, 0}
	accounts.Clear()
	t.Cleanup(func() {
		freeCooldown, freeRetryDelays = savedCooldown, savedDelays
		baseCannotPay.Clear()
		accounts.Clear()
	})
}

// opusWithoutAnlas is NovelAI for an Opus account without Anlas: it refuses
// with 402 every generation it does not give for free (more than one image,
// over 1,048,576 pixels or 28 steps, Enhance Max), naming the call's number,
// and answers the others as hdAnswered does.
func (u *hdUpstream) opusWithoutAnlas(w http.ResponseWriter, r *http.Request, call hdCall) {
	width, height := call.canvas()
	samples, _ := call.parameter("n_samples").(float64)
	steps, _ := call.parameter("steps").(float64)
	enhanceMax, _ := call.parameter("upscaled_enhance").(bool)
	if samples > 1 || width*height > 1_048_576 || steps > 28 || enhanceMax {
		u.refuseAll(w, r, call)
		return
	}
	hdAnswered(w, r, call)
}

// refuseAll is NovelAI for an account that cannot pay any generation: a 402
// naming the call's number.
func (u *hdUpstream) refuseAll(w http.ResponseWriter, _ *http.Request, _ hdCall) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusPaymentRequired)
	_, _ = fmt.Fprintf(w, `{"statusCode":402,"message":"Not enough Anlas (call %d)"}`, len(u.recorded()))
}

// inTurn answers the calls it gets with answers in turn, the last one for
// every further call.
func inTurn(answers ...func(http.ResponseWriter, *http.Request, hdCall)) func(http.ResponseWriter, *http.Request, hdCall) {
	var mu sync.Mutex
	next := 0
	return func(w http.ResponseWriter, r *http.Request, call hdCall) {
		mu.Lock()
		answer := answers[min(next, len(answers)-1)]
		next++
		mu.Unlock()
		answer(w, r, call)
	}
}

// freeShape is what a generation call asked for, as the free fallback tests
// compare it: its path, canvas, steps, n_samples and seed.
func freeShape(call hdCall) [5]any {
	width, height := call.canvas()
	return [5]any{call.path, fmt.Sprintf("%dx%d", width, height), call.parameter("steps"), call.parameter("n_samples"), call.parameter("seed")}
}

// officialMeta is a NovelAI channel on NovelAI's host, which the fake server
// plays through the channel's proxy, with settings.
func officialMeta(server *httptest.Server, key string, settings dto.ChannelOtherSettings) relaycommon.ChannelMeta {
	return relaycommon.ChannelMeta{ChannelBaseUrl: "http://image.novelai.net", ApiKey: key, ChannelSetting: dto.ChannelSettings{Proxy: server.URL}, ChannelOtherSettings: settings}
}

// A channel with the free fallback answers a generation NovelAI refuses with
// 402 by sending it again on the same key within Opus's free limits: the
// canvas within 1,048,576 pixels at about its aspect ratio, at most 28
// steps, one image a call with the seeds seed, seed+1, ... (wrapped past
// MaxSeed), and Enhance Max off, everything else as sent (Variety+ at the
// new canvas). The client gets the images made, billed per image generated
// at the usage of the canvas generated; the consume log says what changed and
// never names Anlas, while the admins' diagnostic carries NovelAI's message.
// A request already within the free shape, or one whose free call fails,
// fails with the relay's own no-Anlas error (noAnlasError), never NovelAI's
// English 402. A free call NovelAI answers with 429 goes again; one whose
// connection broke after it was sent is final. Off, a 402 is the same error,
// and it marks the key all the same.
func TestFreeFallbackGeneratesWithinOpusFreeLimits(t *testing.T) {
	resetGenerationQueue(t)
	resetFree(t)
	upstream, server := newHDUpstream(t)
	upstream.answerBase(t, upstream.opusWithoutAnlas)
	free := dto.ChannelOtherSettings{NovelAIFreeFallback: true, NovelAIHDDisabled: true}
	generate := func(t *testing.T, meta relaycommon.ChannelMeta, request string) (hdRun, []hdCall) {
		t.Helper()
		before := len(upstream.recorded())
		run := runHD(t, context.Background(), meta, "/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"1girl"`+request+`}`)
		return run, upstream.recorded()[before:]
	}
	meta := func(key string) relaycommon.ChannelMeta {
		return relaycommon.ChannelMeta{ChannelBaseUrl: server.URL, ApiKey: key, ChannelOtherSettings: free}
	}
	// refusal is the relay's error for a request the key cannot generate
	// without Anlas: its own 503 with the built-in message, which the relay
	// retries on another channel only while its retry settings leave an
	// attempt (none here), and NovelAI's text in the admins' diagnostic only.
	refusal := func(t *testing.T, run hdRun) string {
		t.Helper()
		var apiErr *types.NewAPIError
		require.ErrorAs(t, run.err, &apiErr)
		assert.Nil(t, run.resp)
		assert.Equal(t, http.StatusServiceUnavailable, apiErr.StatusCode)
		assert.Equal(t, types.ErrorCodeServiceQuotaExhausted, apiErr.GetErrorCode())
		assert.False(t, types.IsSkipRetryError(apiErr))
		assert.Equal(t, "stop", service.DecideRelayRetry(run.c, apiErr, 0).Action)
		assert.NotContains(t, apiErr.Error(), "Not enough Anlas")
		assert.Equal(t, i18n.T(run.c, i18n.MsgNovelAINoAnlas), apiErr.Error())
		diagnostics := run.info.ConversionDiagnostics()
		require.NotEmpty(t, diagnostics)
		last := diagnostics[len(diagnostics)-1]
		assert.Equal(t, "novelai_no_anlas", last.Code)
		return last.Message
	}

	// Off, the 402 marks the key as well (another key of the channel takes
	// what it cannot pay); the relay's last attempt still sends a marked
	// single key the request as asked, and NovelAI's answer decides.
	t.Run("off: NovelAI's 402 is the relay's error and marks the key, nothing read", func(t *testing.T) {
		const key = "pst-free-off"
		off := officialMeta(server, key, dto.ChannelOtherSettings{NovelAIHDDisabled: true})
		run, calls := generate(t, off, `,"size":"1536x1536","steps":40`)
		require.Len(t, calls, 1)
		assert.Contains(t, refusal(t, run), fmt.Sprintf(`NovelAI answered 402 (Not enough Anlas (call %d))`, len(upstream.recorded())))
		refused, marked := baseRefused(key)
		assert.True(t, marked)
		assert.Equal(t, 62, refused.needed)

		run, calls = generate(t, off, `,"size":"1536x1536","steps":40`)
		assert.Len(t, calls, 1, "sent as asked once, never reduced")
		assert.Equal(t, [5]any{"/ai/generate-image", "1536x1536", 40.0, 1.0, calls[0].parameter("seed")}, freeShape(calls[0]))
		refusal(t, run)
		assert.Zero(t, upstream.reads(), "no account read with the table and the fallback off")
		assert.True(t, keyIsFree(key))
	})

	t.Run("one image at the free canvas and steps", func(t *testing.T) {
		run, calls := generate(t, meta("pst-free-one"), `,"size":"1536x1536","steps":40,"seed":42`)

		require.Len(t, calls, 2)
		assert.Equal(t, [5]any{"/ai/generate-image", "1536x1536", 40.0, 1.0, 42.0}, freeShape(calls[0]))
		assert.Equal(t, [5]any{"/ai/generate-image", "1024x1024", 28.0, 1.0, 42.0}, freeShape(calls[1]))
		assert.Equal(t, "Bearer pst-free-one", calls[1].authorization, "the same key")
		assert.Equal(t, calls[0].body["input"], calls[1].body["input"])
		response, images := run.images(t)
		require.Len(t, images, 1)
		assert.Equal(t, "1024x1024", response.Size)
		assert.Equal(t, "1024x1024", sizeOf(t, images[0]))
		assert.Equal(t, int64(42), response.Data[0].Seed)
		assert.Equal(t, 1290, response.Usage.OutputTokens, "the 1024x1024 image generated")
		assert.Equal(t, 1, run.info.SettledImageCount())
		notes := run.adaptor.ConsumeLogContent()
		assert.Equal(t, []*common.Message{
			common.NewMessage("Size {{from}} → {{to}}", map[string]any{"from": "1536x1536", "to": "1024x1024"}),
			common.NewMessage("Steps {{from}} → {{to}}", map[string]any{"from": 40, "to": 28}),
		}, notes)
		for _, note := range notes {
			assert.NotContains(t, note.Error(), "Anlas", "the account's Anlas are the operator's business")
		}
		diagnostics := run.info.ConversionDiagnostics()
		require.Len(t, diagnostics, 1)
		assert.Equal(t, "novelai_free_fallback", diagnostics[0].Code)
		assert.Equal(t, fmt.Sprintf("NovelAI answered 402 (Not enough Anlas (call %d)) to a request of about 62 Anlas; generated within Opus's free limits: 1536x1536 → 1024x1024, steps 40 → 28, 1 of 1 images",
			len(upstream.recorded())-1), diagnostics[0].Message)
	})

	t.Run("a canvas over the free area keeps about its aspect ratio", func(t *testing.T) {
		for size, want := range map[string]string{"1024x1536": "832x1216", "2048x1536": "1152x896", "1920x1088": "1344x768", "1088x1920": "768x1344"} {
			run, calls := generate(t, meta("pst-free-canvas"), `,"size":"`+size+`"`)
			require.Len(t, calls, 2, size)
			assert.Equal(t, [5]any{"/ai/generate-image", want, 28.0, 1.0, calls[0].parameter("seed")}, freeShape(calls[1]), size)
			response, _ := run.images(t)
			assert.Equal(t, want, response.Size, size)
		}
	})

	t.Run("several images are generated one at a time", func(t *testing.T) {
		run, calls := generate(t, meta("pst-free-split"), `,"n":4,"size":"1024x1024","seed":42`)

		require.Len(t, calls, 5)
		assert.Equal(t, [5]any{"/ai/generate-image", "1024x1024", 28.0, 4.0, 42.0}, freeShape(calls[0]))
		for i, call := range calls[1:] {
			assert.Equal(t, [5]any{"/ai/generate-image", "1024x1024", 28.0, 1.0, float64(42 + i)}, freeShape(call), "call %d", i)
		}
		response, images := run.images(t)
		require.Len(t, images, 4)
		assert.Equal(t, []int64{42, 43, 44, 45}, []int64{response.Data[0].Seed, response.Data[1].Seed, response.Data[2].Seed, response.Data[3].Seed})
		assert.Equal(t, 4*1290, response.Usage.OutputTokens)
		assert.Equal(t, 4, run.info.SettledImageCount())
		assert.Equal(t, []*common.Message{common.NewMessage("{{count}} images generated one at a time", map[string]any{"count": 4})}, run.adaptor.ConsumeLogContent())
	})

	t.Run("a split that NovelAI stops delivers the images made", func(t *testing.T) {
		upstream.answerBase(t, inTurn(upstream.opusWithoutAnlas, upstream.opusWithoutAnlas, upstream.opusWithoutAnlas, upstream.refuseAll))
		run, calls := generate(t, meta("pst-free-stopped"), `,"n":4,"size":"1024x1024","seed":42`)

		require.Len(t, calls, 4, "no call after the refused one")
		response, images := run.images(t)
		require.Len(t, images, 2)
		assert.Equal(t, []int64{42, 43}, []int64{response.Data[0].Seed, response.Data[1].Seed})
		assert.Equal(t, 2*1290, response.Usage.OutputTokens)
		assert.Equal(t, 2, run.info.SettledImageCount(), "billed per image generated")
		assert.Equal(t, []*common.Message{common.NewMessage("{{count}} of {{total}} images generated", map[string]any{"count": 2, "total": 4})}, run.adaptor.ConsumeLogContent())
		require.Len(t, run.info.ConversionDiagnostics(), 1)
		assert.True(t, strings.HasSuffix(run.info.ConversionDiagnostics()[0].Message, fmt.Sprintf("4 images one at a time, 2 of 4 images; stopped: NovelAI answered HTTP 402: Not enough Anlas (call %d)", len(upstream.recorded()))), run.info.ConversionDiagnostics()[0].Message)
	})

	t.Run("a request already within the free shape is not sent again", func(t *testing.T) {
		upstream.answerBase(t, upstream.refuseAll)
		run, calls := generate(t, meta("pst-free-within"), `,"size":"1024x1024"`)
		assert.Len(t, calls, 1)
		assert.Contains(t, refusal(t, run), "the request is already within the free limits")
		assert.Empty(t, run.adaptor.ConsumeLogContent())
	})

	t.Run("a free call refused too is the relay's error", func(t *testing.T) {
		upstream.answerBase(t, upstream.refuseAll)
		before := len(upstream.recorded())
		run, calls := generate(t, meta("pst-free-refused"), `,"size":"1536x1536"`)
		require.Len(t, calls, 2)
		message := refusal(t, run)
		assert.Contains(t, message, fmt.Sprintf("NovelAI answered 402 (Not enough Anlas (call %d))", before+1), "NovelAI's first answer")
		assert.Contains(t, message, "the free form failed")
		assert.Empty(t, run.adaptor.ConsumeLogContent())
		assert.Len(t, run.info.ConversionDiagnostics(), 1)
	})

	t.Run("Enhance Max is turned off", func(t *testing.T) {
		run, calls := generate(t, meta("pst-free-enhance-max"), `,"size":"1024x1024","parameters":{"upscaled_enhance":true}`)
		require.Len(t, calls, 2)
		assert.Equal(t, true, calls[0].parameter("upscaled_enhance"))
		assert.NotContains(t, calls[1].body["parameters"], "upscaled_enhance")
		assert.Equal(t, [5]any{"/ai/generate-image", "1024x1024", 28.0, 1.0, calls[0].parameter("seed")}, freeShape(calls[1]))
		assert.Equal(t, []*common.Message{common.NewMessage("Enhance Max turned off")}, run.adaptor.ConsumeLogContent())
	})

	t.Run("Variety+ follows the canvas", func(t *testing.T) {
		_, calls := generate(t, meta("pst-free-variety"), `,"size":"1536x1536","variety":true`)
		require.Len(t, calls, 2)
		assert.Equal(t, 88.57083900622827, calls[0].parameter("skip_cfg_above_sigma"))
		assert.Equal(t, 59.04722600415217, calls[1].parameter("skip_cfg_above_sigma"), "V4.5's Variety+ at 1024x1024, as the web client computes it")
	})

	t.Run("the seeds of a split wrap past the largest", func(t *testing.T) {
		run, calls := generate(t, meta("pst-free-seed"), `,"n":2,"size":"1024x1024","seed":4294967288`)
		require.Len(t, calls, 3)
		assert.Equal(t, []any{float64(MaxSeed), 1.0}, []any{calls[1].parameter("seed"), calls[2].parameter("seed")})
		response, _ := run.images(t)
		assert.Equal(t, []int64{MaxSeed, 1}, []int64{response.Data[0].Seed, response.Data[1].Seed}, "each image reports the seed it was made with")
	})

	t.Run("a free call NovelAI answers with 429 goes again", func(t *testing.T) {
		upstream.answerBase(t, inTurn(upstream.opusWithoutAnlas, hdAnswer(http.StatusTooManyRequests, "application/json", []byte(`{"statusCode":429,"message":"Concurrent generation is locked"}`)), upstream.opusWithoutAnlas))
		run, calls := generate(t, meta("pst-free-busy"), `,"size":"1536x1536"`)
		require.Len(t, calls, 3)
		assert.Equal(t, freeShape(calls[1]), freeShape(calls[2]))
		_, images := run.images(t)
		assert.Len(t, images, 1)
	})

	t.Run("a free call whose connection broke after it was sent is final", func(t *testing.T) {
		const key = "pst-free-cut"
		upstream.answerBase(t, inTurn(upstream.opusWithoutAnlas, func(w http.ResponseWriter, _ *http.Request, _ hdCall) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if assert.NoError(t, err) {
				_ = conn.Close()
			}
		}))
		run, calls := generate(t, officialMeta(server, key, free), `,"size":"1536x1536"`)
		require.Len(t, calls, 2, "never sent a third time")
		var apiErr *types.NewAPIError
		require.ErrorAs(t, run.err, &apiErr)
		assert.Equal(t, http.StatusInternalServerError, apiErr.StatusCode)
		assert.True(t, types.IsSkipRetryError(apiErr), "NovelAI may have generated it")
		assert.True(t, keyIsFree(key))
	})

	t.Run("a client that leaves during a split is billed the images made", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		upstream.answerBase(t, inTurn(upstream.opusWithoutAnlas, upstream.opusWithoutAnlas, func(w http.ResponseWriter, r *http.Request, _ hdCall) {
			cancel()
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		}))
		before := len(upstream.recorded())
		run := runHD(t, ctx, meta("pst-free-left"), "/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"1girl","n":3,"size":"1024x1024"}`)

		assert.Len(t, upstream.recorded(), before+3, "no third free call")
		require.NoError(t, run.err)
		require.Nil(t, run.apiErr)
		var response hdImagesResponse
		require.NoError(t, common.Unmarshal(run.recorder.Body.Bytes(), &response))
		assert.Len(t, response.Data, 1)
		assert.Equal(t, 1, run.info.SettledImageCount())
		assert.Equal(t, []*common.Message{common.NewMessage("{{count}} of {{total}} images generated", map[string]any{"count": 1, "total": 3})}, run.adaptor.ConsumeLogContent())
	})
}

// A request the free fallback served gets no HD: no enhance call, the key
// free once the answer ended, and the consume log saying HD was unavailable,
// as for every request that was due HD and got none. Nor the upscale, which
// spends Anlas too: each image counts as not applicable, the consume log
// never saying why.
func TestFreeFallbackSkipsHDAndTheUpscale(t *testing.T) {
	resetGenerationQueue(t)
	resetUpscale(t)
	resetFree(t)
	upstream, server := newHDUpstream(t)
	upstream.answerBase(t, upstream.opusWithoutAnlas)
	oneAtATime := common.NewMessage("{{count}} images generated one at a time", map[string]any{"count": 2})
	for _, tc := range []struct {
		name     string
		settings dto.ChannelOtherSettings
		paths    []string
		size     string
		notes    []*common.Message
	}{
		{"HD on", dto.ChannelOtherSettings{NovelAIFreeFallback: true}, []string{generateImagePath, generateImagePath, generateImagePath}, "832x1216",
			[]*common.Message{oneAtATime, common.NewMessage("HD unavailable, delivered at the standard size")}},
		// The upscale spends Anlas too: skipped, and not billed.
		{"HD and the upscale on", dto.ChannelOtherSettings{NovelAIFreeFallback: true, NovelAIUpscaleEnabled: true}, []string{generateImagePath, generateImagePath, generateImagePath}, "832x1216",
			[]*common.Message{oneAtATime, common.NewMessage("HD unavailable, delivered at the standard size"), upscaleNote(upscaleNotApplicable, 2)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := "pst-free-hd-" + strings.ReplaceAll(tc.name, " ", "-")
			before := len(upstream.recorded())
			run := runHD(t, context.Background(), officialMeta(server, key, tc.settings), "/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"832x1216","n":2}`)

			var paths []string
			for _, call := range upstream.recorded()[before:] {
				paths = append(paths, call.path)
				assert.NotEqual(t, ActionImg2Img, call.body["action"], "no enhance")
			}
			assert.Equal(t, tc.paths, paths)
			response, images := run.images(t)
			assert.Len(t, images, 2)
			assert.Equal(t, tc.size, response.Size)
			assert.Equal(t, 2*1245, response.Usage.OutputTokens)
			assert.Equal(t, tc.notes, run.adaptor.ConsumeLogContent())
			assert.True(t, keyIsFree(key))
		})
	}
}

// A converted stream asking for one image gets the free call's own stream:
// its previews and its image at the free canvas. One asking for several gets
// them from one call each to /ai/generate-image, as completed events in
// sample order with the usage on the last. A chat gets every image as
// Markdown. Each is billed per image generated.
func TestFreeFallbackStreamsAndChat(t *testing.T) {
	resetFree(t)
	upstream, server := newHDUpstream(t)
	preview := base64.StdEncoding.EncodeToString(testImage(8, 8, solid(color.Gray{Y: 9})))
	// A free stream call gets NovelAI's event stream, any other call
	// opusWithoutAnlas's answer.
	upstream.answerBase(t, func(w http.ResponseWriter, r *http.Request, call hdCall) {
		width, height := call.canvas()
		samples, _ := call.parameter("n_samples").(float64)
		if call.path != generateImageStreamPath || samples > 1 || width*height > 1_048_576 {
			upstream.opusWithoutAnlas(w, r, call)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, sseEvents(t,
			map[string]any{"event_type": "intermediate", "samp_ix": 0, "step_ix": 13, "image": preview},
			map[string]any{"event_type": "final", "samp_ix": 0, "image": base64.StdEncoding.EncodeToString(hdPNG(width, height, hdBaseColor(0)))}))
	})
	send := func(t *testing.T, key, path, body string) (hdRun, []hdCall) {
		t.Helper()
		before := len(upstream.recorded())
		run := runHD(t, context.Background(), relaycommon.ChannelMeta{ChannelBaseUrl: server.URL, ApiKey: key,
			ChannelOtherSettings: dto.ChannelOtherSettings{NovelAIFreeFallback: true, NovelAIHDDisabled: true}}, path, body)
		require.NoError(t, run.err)
		require.Nil(t, run.apiErr)
		return run, upstream.recorded()[before:]
	}

	t.Run("one image: the free call's stream", func(t *testing.T) {
		run, calls := send(t, "pst-free-stream", "/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"1536x1536","stream":true,"partial_images":1,"seed":7}`)

		require.Len(t, calls, 2)
		assert.Equal(t, [5]any{generateImageStreamPath, "1536x1536", 28.0, 1.0, 7.0}, freeShape(calls[0]))
		assert.Equal(t, [5]any{generateImageStreamPath, "1024x1024", 28.0, 1.0, 7.0}, freeShape(calls[1]))
		assert.Equal(t, "sse", calls[1].parameter("stream"))
		assert.Equal(t, "text/event-stream", calls[1].header.Get("Accept"))
		events := streamedEvents(t, run.recorder.Body.String())
		require.Len(t, events, 2)
		assert.Equal(t, []string{"image_generation.partial_image", "image_generation.completed"}, []string{events[0].name, events[1].name})
		assert.Equal(t, "1024x1024", events[1].data["size"])
		assert.Equal(t, 7.0, events[1].data["seed"])
		assert.Equal(t, 1290.0, events[1].data["usage"].(map[string]any)["output_tokens"])
		assert.Equal(t, 1, run.info.SettledImageCount())
	})

	t.Run("several images: one call each, then their completed events", func(t *testing.T) {
		run, calls := send(t, "pst-free-stream-split", "/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"1024x1024","n":2,"stream":true,"partial_images":1,"seed":7}`)

		require.Len(t, calls, 3)
		assert.Equal(t, [5]any{generateImageStreamPath, "1024x1024", 28.0, 2.0, 7.0}, freeShape(calls[0]))
		for i, call := range calls[1:] {
			assert.Equal(t, [5]any{generateImagePath, "1024x1024", 28.0, 1.0, float64(7 + i)}, freeShape(call))
			assert.NotContains(t, call.body["parameters"], "stream")
			assert.False(t, call.acceptSent, "call %d asks for NovelAI's zip", i)
		}
		events := streamedEvents(t, run.recorder.Body.String())
		require.Len(t, events, 2, "no previews")
		for i, event := range events {
			assert.Equal(t, "image_generation.completed", event.name)
			assert.Equal(t, float64(7+i), event.data["seed"])
			assert.Equal(t, "1024x1024", event.data["size"])
		}
		assert.Equal(t, 0.0, events[0].data["usage"].(map[string]any)["output_tokens"])
		assert.Equal(t, 2*1290.0, events[1].data["usage"].(map[string]any)["output_tokens"])
		assert.Equal(t, 2, run.info.SettledImageCount())
		assert.Equal(t, []*common.Message{common.NewMessage("{{count}} images generated one at a time", map[string]any{"count": 2})}, run.adaptor.ConsumeLogContent())
	})

	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("a chat, stream %v", stream), func(t *testing.T) {
			body := `{"model":"nai-diffusion-4-5-full","size":"1024x1024","n":2,"messages":[{"role":"user","content":"1girl"}]}`
			if stream {
				body = `{"model":"nai-diffusion-4-5-full","size":"1024x1024","n":2,"stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"1girl"}]}`
			}
			run, calls := send(t, "pst-free-chat", "/v1/chat/completions", body)

			require.Len(t, calls, 3)
			content := ""
			if stream {
				events := streamedEvents(t, run.recorder.Body.String())
				require.Len(t, events, 6, "role, two images, stop, usage, [DONE]")
				for _, event := range events[1:3] {
					content += event.data["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any)["content"].(string)
				}
				assert.Equal(t, 2*1290.0, events[4].data["usage"].(map[string]any)["completion_tokens"])
			} else {
				var response dto.OpenAITextResponse
				require.NoError(t, common.Unmarshal(run.recorder.Body.Bytes(), &response))
				content = response.Choices[0].Message.StringContent()
				assert.Equal(t, 2*1290, response.Usage.CompletionTokens)
			}
			assert.Equal(t, 2, strings.Count(content, "![image](data:image/png;base64,"))
			assert.Equal(t, 2, run.info.SettledImageCount())
		})
	}
}

// An edit over the free area goes again with its image resized to the free
// canvas, and an infill with its mask, white where it was. A mask that keeps
// no white 8x8 block at the free canvas makes no free call: the request fails
// with the relay's no-Anlas error.
func TestFreeFallbackResizesEditInputs(t *testing.T) {
	resetFree(t)
	upstream, server := newHDUpstream(t)
	upstream.answerBase(t, upstream.opusWithoutAnlas)
	dataURL := func(data []byte) string { return "data:image/png;base64," + base64.StdEncoding.EncodeToString(data) }
	source := dataURL(testImage(96, 96, solid(color.NRGBA{R: 200, G: 80, B: 40, A: 255})))
	send := func(t *testing.T, key, extra string) (hdRun, []hdCall) {
		t.Helper()
		before := len(upstream.recorded())
		run := runHD(t, context.Background(), relaycommon.ChannelMeta{ChannelBaseUrl: server.URL, ApiKey: key, ChannelOtherSettings: dto.ChannelOtherSettings{NovelAIFreeFallback: true}},
			"/v1/images/edits", `{"model":"nai-diffusion-4-5-full","prompt":"a red scarf","size":"1536x1536","image":"`+source+`"`+extra+`}`)
		return run, upstream.recorded()[before:]
	}
	edit := func(t *testing.T, key, extra string) (hdRun, []hdCall) {
		t.Helper()
		run, calls := send(t, key, extra)
		require.NoError(t, run.err)
		return run, calls
	}

	t.Run("img2img", func(t *testing.T) {
		upstream.enhance(upstream.opusWithoutAnlas, upstream.opusWithoutAnlas)
		run, calls := edit(t, "pst-free-img2img", "")

		require.Len(t, calls, 2)
		for i, call := range calls {
			assert.Equal(t, ActionImg2Img, call.body["action"])
			assert.Equal(t, calls[0].parameter("strength"), call.parameter("strength"))
			size := []int{1536, 1024}[i]
			assert.Equal(t, image.Pt(size, size), decodedBase64Image(t, call.parameter("image")).Bounds().Size(), "call %d", i)
		}
		response, _ := run.images(t)
		assert.Equal(t, "1024x1024", response.Size)
	})

	t.Run("infill", func(t *testing.T) {
		// OpenAI's mask: the transparent left half is repainted.
		mask := testImage(96, 96, func(x, _ int) color.Color {
			if x < 48 {
				return color.NRGBA{}
			}
			return color.NRGBA{A: 255}
		})
		run, calls := edit(t, "pst-free-infill", `,"mask":"`+dataURL(mask)+`"`)

		require.Len(t, calls, 2)
		assert.Equal(t, ActionInfill, calls[1].body["action"])
		resized := decodedBase64Image(t, calls[1].parameter("mask"))
		require.Equal(t, image.Pt(1024, 1024), resized.Bounds().Size())
		for _, point := range []image.Point{{0, 0}, {500, 1000}, {511, 512}} {
			assert.Equal(t, color.RGBAModel.Convert(color.White), color.RGBAModel.Convert(resized.At(point.X, point.Y)), "repainted at %v", point)
		}
		for _, point := range []image.Point{{512, 0}, {900, 500}, {1023, 1023}} {
			assert.Equal(t, color.RGBAModel.Convert(color.Black), color.RGBAModel.Convert(resized.At(point.X, point.Y)), "kept at %v", point)
		}
		assert.Equal(t, image.Pt(1024, 1024), decodedBase64Image(t, calls[1].parameter("image")).Bounds().Size())
		response, _ := run.images(t)
		assert.Equal(t, "1024x1024", response.Size)
	})

	t.Run("a mask with no white block at the free canvas", func(t *testing.T) {
		// One transparent pixel of 192x192 is one 8x8 block at 1536x1536.
		mask := testImage(192, 192, func(x, y int) color.Color {
			if x == 0 && y == 0 {
				return color.NRGBA{}
			}
			return color.NRGBA{A: 255}
		})
		run, calls := send(t, "pst-free-infill-dot", `,"mask":"`+dataURL(mask)+`"`)

		assert.Len(t, calls, 1, "no free call")
		var apiErr *types.NewAPIError
		require.ErrorAs(t, run.err, &apiErr)
		assert.Equal(t, http.StatusServiceUnavailable, apiErr.StatusCode)
		assert.Equal(t, i18n.T(run.c, i18n.MsgNovelAINoAnlas), apiErr.Error())
		assert.Nil(t, run.resp)
		assert.Empty(t, run.adaptor.ConsumeLogContent())
	})
}

// runNative sends a native NovelAI request in relay mode mode through the
// adaptor, as NovelAIImageHelper does: the client's body as the replayable
// body, DoRequest, and DoResponse when NovelAI answered 2xx. samples is the
// reservation; setup may change the context (its request or writer) before
// the send.
func runNative(t *testing.T, meta relaycommon.ChannelMeta, mode int, header http.Header, body []byte, samples int, setup ...func(*gin.Context)) hdRun {
	t.Helper()
	savedTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = savedTimeout })
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	path, _ := relayconstant.NovelAIPath(mode)
	c.Request = httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	c.Request.Header = header.Clone()
	meta.ChannelType = constant.ChannelTypeNovelAI
	run := hdRun{c: c, recorder: recorder, adaptor: &Adaptor{}}
	run.info = &relaycommon.RelayInfo{ChannelMeta: &meta, RelayFormat: relayconstant.RelayFormatNovelAI, RelayMode: mode, ImageRequestCount: samples}
	outbound, closer, err := relaycommon.NewOutboundJSONBody(body)
	require.NoError(t, err)
	defer closer.Close()
	for _, change := range setup {
		change(c)
	}
	resp, err := run.adaptor.DoRequest(c, run.info, outbound)
	if run.err = err; err != nil {
		return run
	}
	run.resp = resp.(*http.Response)
	if run.resp.StatusCode >= http.StatusOK && run.resp.StatusCode < http.StatusMultipleChoices {
		_, run.apiErr = run.adaptor.DoResponse(c, run.resp, run.info)
	}
	return run
}

// The native routes get the free fallback too, from the client's own body:
// JSON, keys matched case-insensitively and changed under the spelling the
// client used, or a multipart form sent again under the client's boundary
// with only its request part changed. Several images come back as one answer
// in the format the client takes (a zip, or JSON), WebP included, billed per
// image generated at the usage of the free canvas; a stream asking for
// several gets its first image only, its events as NovelAI sent them. An
// edit whose image is a form part, or whose mask has transparent pixels,
// cannot be resized: it fails with the relay's no-Anlas error, as every 402
// does with the fallback off.
func TestFreeFallbackOnTheNativeRoutes(t *testing.T) {
	resetFree(t)
	upstream, server := newHDUpstream(t)
	upstream.answerBase(t, upstream.opusWithoutAnlas)
	free := relaycommon.ChannelMeta{ChannelBaseUrl: server.URL, ApiKey: "pst-free-native", ChannelOtherSettings: dto.ChannelOtherSettings{NovelAIFreeFallback: true}}
	jsonHeader := http.Header{"Content-Type": {"application/json"}}
	send := func(t *testing.T, meta relaycommon.ChannelMeta, mode int, header http.Header, body string, samples int) (hdRun, []hdCall) {
		t.Helper()
		before := len(upstream.recorded())
		run := runNative(t, meta, mode, header, []byte(body), samples)
		require.NoError(t, run.err)
		require.Nil(t, run.apiErr)
		return run, upstream.recorded()[before:]
	}
	// refused sends a request the relay refuses with its no-Anlas error.
	refused := func(t *testing.T, meta relaycommon.ChannelMeta, header http.Header, body string) []hdCall {
		t.Helper()
		before := len(upstream.recorded())
		run := runNative(t, meta, relayconstant.RelayModeNovelAIGenerateImage, header, []byte(body), 1)
		var apiErr *types.NewAPIError
		require.ErrorAs(t, run.err, &apiErr)
		assert.Equal(t, http.StatusServiceUnavailable, apiErr.StatusCode)
		assert.Equal(t, i18n.T(run.c, i18n.MsgNovelAINoAnlas), apiErr.Error())
		assert.NotContains(t, apiErr.Error(), "Not enough Anlas", "NovelAI's text goes to the logs only")
		assert.Nil(t, run.resp)
		return upstream.recorded()[before:]
	}
	const twoLarge = `{"input":"1girl","model":"nai-diffusion-4-5-full","action":"generate","parameters":{"width":1536,"height":1536,"n_samples":2}}`
	split := []*common.Message{common.NewMessage("Size {{from}} → {{to}}", map[string]any{"from": "1536x1536", "to": "1024x1024"}),
		common.NewMessage("{{count}} images generated one at a time", map[string]any{"count": 2})}

	t.Run("off: NovelAI's 402 is the relay's error", func(t *testing.T) {
		off := free
		off.ChannelOtherSettings = dto.ChannelOtherSettings{}
		assert.Len(t, refused(t, off, jsonHeader, twoLarge), 1)
	})

	for _, tc := range []struct {
		accept, contentType string
	}{{"", "application/x-zip-compressed"}, {"application/json", "application/json"}} {
		t.Run("several images as one answer, Accept "+tc.accept, func(t *testing.T) {
			header := jsonHeader.Clone()
			if tc.accept != "" {
				header.Set("Accept", tc.accept)
			}
			run, calls := send(t, free, relayconstant.RelayModeNovelAIGenerateImage, header, twoLarge, 2)

			require.Len(t, calls, 3)
			seed, _ := calls[1].parameter("seed").(float64)
			for i, call := range calls[1:] {
				assert.Equal(t, [5]any{generateImagePath, "1024x1024", nil, 1.0, seed + float64(i)}, freeShape(call), "call %d", i)
			}
			assert.Equal(t, tc.contentType, run.recorder.Header().Get("Content-Type"))
			images, err := ParseImages(run.recorder.Body.Bytes())
			require.NoError(t, err)
			require.Len(t, images, 2)
			for _, data := range images {
				assert.Equal(t, "1024x1024", sizeOf(t, data))
			}
			assert.Equal(t, 2, run.info.SettledImageCount())
			assert.Equal(t, 1290, run.adaptor.ServedTokens(GenerationTokens{PerImage: 3870}).PerImage, "the canvas generated")
			assert.Equal(t, split, run.adaptor.ConsumeLogContent())
		})
	}

	t.Run("WebP images reach the client as a zip or as JSON, counted by the fallback", func(t *testing.T) {
		webp, err := base64.StdEncoding.DecodeString("UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA==")
		require.NoError(t, err)
		upstream.answerBase(t, func(w http.ResponseWriter, r *http.Request, call hdCall) {
			if samples, _ := call.parameter("n_samples").(float64); samples > 1 {
				upstream.refuseAll(w, r, call)
				return
			}
			var archive bytes.Buffer
			writer := zip.NewWriter(&archive)
			entry, _ := writer.Create("image_0.webp")
			_, _ = entry.Write(webp)
			_ = writer.Close()
			w.Header().Set("Content-Type", "application/zip")
			_, _ = w.Write(archive.Bytes())
		})
		run, calls := send(t, free, relayconstant.RelayModeNovelAIGenerateImage, jsonHeader,
			`{"input":"1girl","model":"nai-diffusion-4-5-full","action":"generate","parameters":{"n_samples":2,"image_format":"webp"}}`, 2)

		require.Len(t, calls, 3)
		archive, err := zip.NewReader(bytes.NewReader(run.recorder.Body.Bytes()), int64(run.recorder.Body.Len()))
		require.NoError(t, err)
		var names []string
		for _, file := range archive.File {
			names = append(names, file.Name)
		}
		assert.Equal(t, []string{"image_0.webp", "image_1.webp"}, names)
		assert.Equal(t, 2, run.info.SettledImageCount(), "the relay counts the PNG entries only; the fallback counted these")

		// The relay turns a zip into JSON from its PNG entries only, so the
		// fallback answers a client that takes JSON in JSON itself.
		header := jsonHeader.Clone()
		header.Set("Accept", "application/json")
		run, calls = send(t, free, relayconstant.RelayModeNovelAIGenerateImage, header,
			`{"input":"1girl","model":"nai-diffusion-4-5-full","action":"generate","parameters":{"n_samples":2,"image_format":"webp"}}`, 2)

		require.Len(t, calls, 3)
		assert.Equal(t, "application/json", run.recorder.Header().Get("Content-Type"))
		var answer struct {
			Images []struct {
				Image string `json:"image"`
			} `json:"images"`
		}
		require.NoError(t, common.Unmarshal(run.recorder.Body.Bytes(), &answer))
		require.Len(t, answer.Images, 2)
		for _, image := range answer.Images {
			assert.Equal(t, base64.StdEncoding.EncodeToString(webp), image.Image)
		}
		assert.Equal(t, 2, run.info.SettledImageCount())
	})

	t.Run("keys are matched and changed as the client spells them", func(t *testing.T) {
		upstream.answerBase(t, inTurn(upstream.refuseAll, hdAnswer(http.StatusOK, "application/zip", hdZip(hdPNG(1024, 1024, hdBaseColor(0))))))
		_, calls := send(t, free, relayconstant.RelayModeNovelAIGenerateImage, jsonHeader,
			`{"input":"1girl","model":"nai-diffusion-4-5-full","action":"generate","parameters":{"Width":1536,"Height":1536,"N_Samples":2}}`, 2)

		require.Len(t, calls, 3)
		for _, call := range calls[1:] {
			parameters := call.body["parameters"].(map[string]any)
			assert.Equal(t, []any{1024.0, 1024.0, 1.0}, []any{parameters["Width"], parameters["Height"], parameters["N_Samples"]})
			assert.NotContains(t, parameters, "width")
			assert.NotContains(t, parameters, "height")
			assert.NotContains(t, parameters, "n_samples")
		}
	})

	form := func(t *testing.T, requestJSON string) (string, []byte) {
		t.Helper()
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		image, err := writer.CreateFormFile("image", "source.png")
		require.NoError(t, err)
		_, err = image.Write([]byte("\x89PNG\r\n\x1a\nsource"))
		require.NoError(t, err)
		vibe, err := writer.CreateFormField("reference_image_multiple_0")
		require.NoError(t, err)
		_, err = vibe.Write([]byte("vibe bytes"))
		require.NoError(t, err)
		request, err := writer.CreateFormFile("request", "blob")
		require.NoError(t, err)
		_, err = request.Write([]byte(requestJSON))
		require.NoError(t, err)
		require.NoError(t, writer.Close())
		return writer.FormDataContentType(), body.Bytes()
	}
	parts := func(t *testing.T, contentType string, body []byte) []freePart {
		t.Helper()
		_, params, err := mime.ParseMediaType(contentType)
		require.NoError(t, err)
		reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
		var parts []freePart
		for {
			part, err := reader.NextRawPart()
			if errors.Is(err, io.EOF) {
				return parts
			}
			require.NoError(t, err)
			data, err := io.ReadAll(part)
			require.NoError(t, err)
			parts = append(parts, freePart{header: part.Header, body: data})
		}
	}

	t.Run("a form goes again under its boundary, only its request changed", func(t *testing.T) {
		contentType, body := form(t, `{"input":"a fox","model":"nai-diffusion-4-5-full","action":"generate","parameters":{"width":1024,"height":1024,"n_samples":2,"steps":40}}`)
		_, calls := send(t, free, relayconstant.RelayModeNovelAIGenerateImage, http.Header{"Content-Type": {contentType}}, string(body), 2)

		require.Len(t, calls, 3)
		sent := parts(t, contentType, body)
		for i, call := range calls[1:] {
			assert.Equal(t, contentType, call.contentType, "the client's boundary")
			got := parts(t, call.contentType, call.raw)
			require.Len(t, got, len(sent))
			for j := range sent[:2] {
				assert.Equal(t, sent[j].body, got[j].body, "call %d part %d is as sent", i, j)
				assert.Equal(t, sent[j].header, got[j].header, "call %d part %d", i, j)
			}
			assert.Equal(t, []any{1.0, 28.0}, []any{call.parameter("n_samples"), call.parameter("steps")})
		}
	})

	t.Run("an edit whose image is a form part is refused", func(t *testing.T) {
		upstream.enhance(upstream.opusWithoutAnlas)
		contentType, body := form(t, `{"input":"a fox","model":"nai-diffusion-4-5-full","action":"img2img","parameters":{"width":1536,"height":1536,"n_samples":1}}`)
		assert.Len(t, refused(t, free, http.Header{"Content-Type": {contentType}}, string(body)), 1)
	})

	t.Run("an infill whose mask has transparent pixels is refused", func(t *testing.T) {
		source := base64.StdEncoding.EncodeToString(hdPNG(1536, 1536, hdBaseColor(0)))
		mask := base64.StdEncoding.EncodeToString(testImage(1536, 1536, func(x, _ int) color.Color {
			if x < 768 {
				return color.NRGBA{}
			}
			return color.NRGBA{R: 255, G: 255, B: 255, A: 255}
		}))
		assert.Len(t, refused(t, free, jsonHeader,
			`{"input":"1girl","model":"nai-diffusion-4-5-full-inpainting","action":"infill","parameters":{"width":1536,"height":1536,"n_samples":1,"image":"`+source+`","mask":"`+mask+`"}}`), 1)
	})

	t.Run("a stream asking for several images gets the first", func(t *testing.T) {
		events := "event: final\ndata: {\"event_type\":\"final\",\"samp_ix\":0,\"image\":\"aGk=\"}\n\n"
		upstream.answerBase(t, func(w http.ResponseWriter, r *http.Request, call hdCall) {
			if samples, _ := call.parameter("n_samples").(float64); samples > 1 {
				upstream.refuseAll(w, r, call)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, events)
		})
		run, calls := send(t, free, relayconstant.RelayModeNovelAIGenerateImageStream, jsonHeader,
			`{"input":"1girl","model":"nai-diffusion-4-5-full","action":"generate","parameters":{"n_samples":3,"stream":"sse"}}`, 3)

		require.Len(t, calls, 2)
		assert.Equal(t, generateImageStreamPath, calls[1].path)
		assert.Equal(t, 1.0, calls[1].parameter("n_samples"))
		assert.Equal(t, "sse", calls[1].parameter("stream"))
		assert.Equal(t, events, run.recorder.Body.String(), "NovelAI's stream as sent")
		assert.Equal(t, 1, run.info.SettledImageCount())
		assert.Equal(t, 1245, run.adaptor.ServedTokens(GenerationTokens{}).PerImage)
		assert.Equal(t, []*common.Message{common.NewMessage("{{count}} of {{total}} images generated", map[string]any{"count": 1, "total": 3})}, run.adaptor.ConsumeLogContent())
	})
}

// serverWarnings collects the warning and error lines the server logs while a
// test runs (captureWarnings).
type serverWarnings struct {
	mu    sync.Mutex
	lines bytes.Buffer
}

func (w *serverWarnings) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.lines.Write(p)
}

func (w *serverWarnings) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.lines.String()
}

// captureWarnings sends the server's warning and error lines to the returned
// collector until the test ends.
func captureWarnings(t *testing.T) *serverWarnings {
	t.Helper()
	warnings := &serverWarnings{}
	common.LogWriterMu.Lock()
	previous := gin.DefaultErrorWriter
	gin.DefaultErrorWriter = warnings
	common.LogWriterMu.Unlock()
	t.Cleanup(func() {
		common.LogWriterMu.Lock()
		gin.DefaultErrorWriter = previous
		common.LogWriterMu.Unlock()
	})
	return warnings
}

// A request the free fallback served is billed the images its free calls
// generated, also when the client leaves before the answer reached it: the
// server's warning that the client left names that count, not the images the
// request reserved.
func TestFreeFallbackWarningsNameTheImagesBilledWhenTheClientLeaves(t *testing.T) {
	resetFree(t)
	upstream, server := newHDUpstream(t)
	meta := relaycommon.ChannelMeta{ChannelBaseUrl: server.URL, ApiKey: "pst-free-left",
		ChannelOtherSettings: dto.ChannelOtherSettings{NovelAIFreeFallback: true, NovelAIHDDisabled: true}}

	// Three images at 1536x1536: NovelAI refuses the request and the third
	// free call, so two images are generated, and the client's connection
	// breaks on the first write of the answer.
	for _, tc := range []struct {
		name, path, body, warning string
	}{
		{"images", "/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"1536x1536","n":3}`,
			"NovelAI response stopped before it reached the client, billing 2 images: broken pipe"},
		{"images stream", "/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"1536x1536","n":3,"stream":true}`,
			"NovelAI client left the stream after 0 of 2 images, billing 2 images"},
		{"chat", "/v1/chat/completions", `{"model":"nai-diffusion-4-5-full","size":"1536x1536","n":3,"messages":[{"role":"user","content":"1girl"}]}`,
			"NovelAI response stopped before it reached the client, billing 2 images: broken pipe"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			warnings := captureWarnings(t)
			upstream.answerBase(t, inTurn(upstream.refuseAll, hdAnswered, hdAnswered, upstream.refuseAll))
			run := runHD(t, context.Background(), meta, tc.path, tc.body, func(c *gin.Context) {
				c.Writer = &failingWriter{ResponseWriter: c.Writer}
			})
			require.NoError(t, run.err)
			assert.Equal(t, 2, run.info.SettledImageCount())
			assert.Contains(t, warnings.String(), tc.warning)
		})
	}

	// A native stream asking for three images makes one free call; the client
	// leaves after its first event, which also ends NovelAI's answer.
	t.Run("native stream", func(t *testing.T) {
		warnings := captureWarnings(t)
		upstream.answerBase(t, func(w http.ResponseWriter, r *http.Request, call hdCall) {
			if samples, _ := call.parameter("n_samples").(float64); samples > 1 {
				upstream.refuseAll(w, r, call)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: intermediate\ndata: {\"event_type\":\"intermediate\",\"samp_ix\":0,\"step_ix\":1}\n\n")
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		run := runNative(t, meta, relayconstant.RelayModeNovelAIGenerateImageStream, http.Header{"Content-Type": {"application/json"}},
			[]byte(`{"input":"1girl","model":"nai-diffusion-4-5-full","action":"generate","parameters":{"n_samples":3,"stream":"sse"}}`), 3,
			func(c *gin.Context) {
				c.Request = c.Request.WithContext(ctx)
				c.Writer = &cancelAfterWriter{ResponseWriter: c.Writer, needle: "intermediate", cancel: cancel}
			})
		require.NoError(t, run.err)
		assert.Equal(t, 1, run.info.SettledImageCount())
		assert.Regexp(t, `NovelAI response stopped after \d+ bytes, billing 1 images: `, warnings.String())
	})
}

// On NovelAI's own host a 402 marks the key out of Anlas: for freeCooldown its
// requests that cost at least as much as the cheapest one NovelAI refused go,
// on the relay's last attempt and with no other key of the channel to pay,
// to the free shape at once, without the paid attempt, while a cheaper one is
// first sent as asked. A balance read with enough Anlas, a paid answer on the
// key, or a direct free call NovelAI rejects for another reason lifts the
// mark. The 60 s refusal mark of the queue follows the answer the request
// got: a 402 the fallback served leaves the key with the others, one it did
// not marks it as before. A forwarder base URL is never marked.
func TestFreeFallbackSkipsThePaidAttemptWhileTheKeyIsOutOfAnlas(t *testing.T) {
	resetGenerationQueue(t)
	resetFree(t)
	upstream, server := newHDUpstream(t)
	upstream.answerBase(t, upstream.opusWithoutAnlas)
	free := dto.ChannelOtherSettings{NovelAIFreeFallback: true, NovelAIHDDisabled: true}
	send := func(t *testing.T, meta relaycommon.ChannelMeta, request string) (hdRun, []string) {
		t.Helper()
		before := len(upstream.recorded())
		run := runHD(t, context.Background(), meta, "/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"1girl"`+request+`}`)
		var shapes []string
		for _, call := range upstream.recorded()[before:] {
			width, height := call.canvas()
			shapes = append(shapes, fmt.Sprintf("%dx%d steps %v", width, height, call.parameter("steps")))
		}
		return run, shapes
	}
	generate := func(t *testing.T, meta relaycommon.ChannelMeta, request string) (hdRun, []string) {
		t.Helper()
		run, shapes := send(t, meta, request)
		require.NoError(t, run.err)
		return run, shapes
	}
	refusedForAMinute := func(key string) bool {
		generationLinesMu.Lock()
		defer generationLinesMu.Unlock()
		_, refused := generationRefused[sha256.Sum256([]byte(key))]
		return refused
	}
	// About 62 Anlas, and 27 for the cheaper request.
	const large, cheaper = `,"size":"1536x1536","steps":40`, `,"size":"832x1216","steps":40`
	paidThenFree, freeOnly := []string{"1536x1536 steps 40", "1024x1024 steps 28"}, []string{"1024x1024 steps 28"}

	t.Run("the requests that cost as much go to the free shape at once", func(t *testing.T) {
		const key = "pst-free-mark"
		meta := officialMeta(server, key, free)
		_, shapes := generate(t, meta, large)
		assert.Equal(t, paidThenFree, shapes)
		refusal, marked := baseRefused(key)
		require.True(t, marked)
		assert.Equal(t, 62, refusal.needed)
		assert.False(t, refusedForAMinute(key), "a 402 the fallback served does not put the key behind the others")

		run, shapes := generate(t, meta, large)
		assert.Equal(t, freeOnly, shapes)
		response, _ := run.images(t)
		assert.Equal(t, "1024x1024", response.Size)
		diagnostics := run.info.ConversionDiagnostics()
		require.Len(t, diagnostics, 1)
		assert.Equal(t, fmt.Sprintf("the key was out of Anlas until %s (NovelAI refused about 62 Anlas); sent within Opus's free limits directly: 1536x1536 → 1024x1024, steps 40 → 28, 1 of 1 images",
			refusal.until.Format(time.TimeOnly)), diagnostics[0].Message)
		assert.Equal(t, []*common.Message{
			common.NewMessage("Size {{from}} → {{to}}", map[string]any{"from": "1536x1536", "to": "1024x1024"}),
			common.NewMessage("Steps {{from}} → {{to}}", map[string]any{"from": 40, "to": 28}),
		}, run.adaptor.ConsumeLogContent())
		assert.True(t, keyIsFree(key))
	})

	t.Run("a cheaper request is sent as asked first", func(t *testing.T) {
		const key = "pst-free-cheaper"
		meta := officialMeta(server, key, free)
		generate(t, meta, large)
		_, shapes := generate(t, meta, cheaper)
		assert.Equal(t, []string{"832x1216 steps 40", "832x1216 steps 28"}, shapes)
		refusal, _ := baseRefused(key)
		assert.Equal(t, 27, refusal.needed, "the cheapest refused price")
	})

	t.Run("a balance read with enough Anlas lifts the mark", func(t *testing.T) {
		const key = "pst-free-balance"
		meta := officialMeta(server, key, free)
		generate(t, meta, large)
		NoteAnlas(key, 61)
		_, shapes := generate(t, meta, large)
		assert.Equal(t, freeOnly, shapes, "61 Anlas do not pay a 62-Anlas request")
		NoteAnlas(key, 62)
		_, shapes = generate(t, meta, large)
		assert.Equal(t, paidThenFree, shapes)
	})

	t.Run("the mark ends after freeCooldown", func(t *testing.T) {
		freeCooldown = 0
		t.Cleanup(func() { freeCooldown = 10 * time.Minute })
		const key = "pst-free-expired"
		meta := officialMeta(server, key, free)
		generate(t, meta, large)
		_, shapes := generate(t, meta, large)
		assert.Equal(t, paidThenFree, shapes)
	})

	t.Run("a paid answer on the key lifts the mark", func(t *testing.T) {
		const key = "pst-free-paid"
		meta := officialMeta(server, key, free)
		generate(t, meta, large)
		upstream.answerBase(t, hdAnswered)
		_, shapes := generate(t, meta, cheaper)
		assert.Equal(t, []string{"832x1216 steps 40"}, shapes)
		_, marked := baseRefused(key)
		assert.False(t, marked)
	})

	t.Run("a direct free call NovelAI rejects otherwise lifts the mark", func(t *testing.T) {
		const key = "pst-free-rejected"
		meta := officialMeta(server, key, free)
		generate(t, meta, large)
		upstream.answerBase(t, inTurn(hdAnswer(http.StatusBadRequest, "application/json", []byte(`{"statusCode":400,"message":"bad canvas"}`)), upstream.opusWithoutAnlas))
		run, shapes := generate(t, meta, large)
		assert.Equal(t, freeOnly, shapes)
		assert.Equal(t, http.StatusBadRequest, run.resp.StatusCode, "the free call's own answer")
		_, marked := baseRefused(key)
		assert.False(t, marked)
		_, shapes = generate(t, meta, large)
		assert.Equal(t, paidThenFree, shapes, "sent as asked again")
	})

	t.Run("a 402 the fallback did not serve puts the key behind the others", func(t *testing.T) {
		const key = "pst-free-unserved"
		upstream.answerBase(t, upstream.refuseAll)
		run, shapes := send(t, officialMeta(server, key, free), large)
		assert.Equal(t, paidThenFree, shapes)
		var apiErr *types.NewAPIError
		require.ErrorAs(t, run.err, &apiErr)
		assert.Equal(t, http.StatusServiceUnavailable, apiErr.StatusCode)
		assert.True(t, refusedForAMinute(key))
	})

	t.Run("a forwarder base URL is never marked", func(t *testing.T) {
		const key = "pst-free-forwarder"
		meta := relaycommon.ChannelMeta{ChannelBaseUrl: server.URL, ApiKey: key, ChannelOtherSettings: free}
		for range 2 {
			_, shapes := generate(t, meta, large)
			assert.Equal(t, paidThenFree, shapes)
		}
		_, marked := baseRefused(key)
		assert.False(t, marked)
	})

	// A multi-key channel sends a key out of Anlas only the requests that cost
	// less than the cheapest one NovelAI refused on it: one free on Opus is
	// generated there as asked, a dearer one goes in full to a key with Anlas,
	// and a cheaper paid one is tried there as asked first, then, refused, as
	// asked on the key with Anlas: the free fallback comes last.
	t.Run("a multi-key channel sends a key out of Anlas the requests that cost less", func(t *testing.T) {
		cacheEnabled := common.MemoryCacheEnabled
		common.MemoryCacheEnabled = true
		t.Cleanup(func() { common.MemoryCacheEnabled = cacheEnabled })
		const channelID = 964_002
		const rich, poor = "pst-free-multi-rich", "pst-free-multi-poor"
		model.CacheUpdateChannel(&model.Channel{Id: channelID, Key: rich + "\n" + poor, Status: common.ChannelStatusEnabled,
			ChannelInfo: model.ChannelInfo{IsMultiKey: true, MultiKeySize: 2, MultiKeyMode: constant.MultiKeyModePolling}})
		upstream.answerBase(t, func(w http.ResponseWriter, r *http.Request, call hdCall) {
			if call.authorization == "Bearer "+rich {
				hdAnswered(w, r, call)
				return
			}
			upstream.opusWithoutAnlas(w, r, call)
		})
		noteBaseRefusal(poor, 62, false)
		// The distributor picked the key out of Anlas, as idle as the other.
		meta := officialMeta(server, poor, free)
		meta.ChannelId, meta.ChannelIsMultiKey, meta.ChannelMultiKeyIndex = channelID, true, 1
		for _, tc := range []struct {
			request string
			keys    []string
			shapes  []string
		}{
			{`,"size":"832x1216","steps":28`, []string{poor}, []string{"832x1216 steps 28"}},
			{large, []string{rich}, []string{"1536x1536 steps 40"}},
			{cheaper, []string{poor, rich}, []string{"832x1216 steps 40", "832x1216 steps 40"}},
		} {
			before := len(upstream.recorded())
			run, shapes := generate(t, meta, tc.request)
			assert.Equal(t, tc.shapes, shapes, tc.request)
			var keys []string
			for _, call := range upstream.recorded()[before:] {
				keys = append(keys, strings.TrimPrefix(call.authorization, "Bearer "))
			}
			assert.Equal(t, tc.keys, keys, tc.request)
			assert.Equal(t, tc.keys[len(tc.keys)-1], run.info.ApiKey, "served by the last key")
		}
		refusal, _ := baseRefused(poor)
		assert.Equal(t, 27, refusal.needed, "the cheaper request's 402 marked it")
	})
}

// keyAnswers answers the base generations of each key (its Bearer token) of
// answers with its answer, and those of any other key as hdAnswered does.
func keyAnswers(answers map[string]func(http.ResponseWriter, *http.Request, hdCall)) func(http.ResponseWriter, *http.Request, hdCall) {
	return func(w http.ResponseWriter, r *http.Request, call hdCall) {
		if answer, ok := answers[strings.TrimPrefix(call.authorization, "Bearer ")]; ok {
			answer(w, r, call)
			return
		}
		hdAnswered(w, r, call)
	}
}

// notEnoughAnlas is NovelAI's 402 for an account with available of the
// required Anlas.
func notEnoughAnlas(required, available int) func(http.ResponseWriter, *http.Request, hdCall) {
	return hdAnswer(http.StatusPaymentRequired, "application/json", fmt.Appendf(nil, `{"statusCode":402,"message":"Not enough Anlas. Required: %d, Available: %d"}`, required, available))
}

// multiKeyMeta is a multi-key NovelAI channel id (polling) on NovelAI's host,
// which the fake server plays through the channel's proxy, with settings and
// keys, the distributor having picked keys[pick]; the channel is in the
// memory cache for the test.
func multiKeyMeta(t *testing.T, server *httptest.Server, id, pick int, settings dto.ChannelOtherSettings, keys ...string) relaycommon.ChannelMeta {
	t.Helper()
	cacheEnabled := common.MemoryCacheEnabled
	common.MemoryCacheEnabled = true
	t.Cleanup(func() { common.MemoryCacheEnabled = cacheEnabled })
	model.CacheUpdateChannel(&model.Channel{Id: id, Key: strings.Join(keys, "\n"), Status: common.ChannelStatusEnabled,
		ChannelInfo: model.ChannelInfo{IsMultiKey: true, MultiKeySize: len(keys), MultiKeyMode: constant.MultiKeyModePolling}})
	meta := officialMeta(server, keys[pick], settings)
	meta.ChannelType, meta.ChannelId, meta.ChannelIsMultiKey, meta.ChannelMultiKeyIndex = constant.ChannelTypeNovelAI, id, true, pick
	return meta
}

// A key that cannot pay for a generation (NovelAI's 402, a 402's mark for a
// call at least as dear, an account read short of the call's Anlas) hands
// the request, unchanged, to the channel's next key that can; each key gets
// it at most once, the refused ones cost nothing, and the attempt is billed
// by the key that served it. Once no key can, the attempt fails with the
// relay's own 503, which never disables the channel or a key, is not an
// upstream balance error, and is retried on another channel while the
// relay's retry settings leave an attempt: the free fallback comes on the
// last attempt only, on a key whose account generates the free form. Only a
// 402 moves the request: NovelAI's other answers, a send that may have
// reached NovelAI, a full line on every other key and a client that leaves
// end the attempt as before, and no slot stays held. The admins'
// diagnostic and the server log name each key by its index; the user's
// log names neither keys nor Anlas. A key taken as one that may generate the
// call free whose read shows it costing Anlas waits, released, for the keys
// not known to cost Anlas for it: the request is served on the first whose
// read shows it free, and pays as asked on the first key put off only when
// none does, each key read once in the attempt.
func TestBaseGenerationGoesToTheChannelsKeysThatCanPay(t *testing.T) {
	resetGenerationQueue(t)
	resetFree(t)
	billing_setting.ResetNovelAIPricingForTest()
	t.Cleanup(billing_setting.ResetNovelAIPricingForTest)
	savedRetries := common.RetryTimes
	t.Cleanup(func() { common.RetryTimes = savedRetries })
	upstream, server := newHDUpstream(t)
	free := dto.ChannelOtherSettings{NovelAIFreeFallback: true, NovelAIHDDisabled: true}
	plain := dto.ChannelOtherSettings{NovelAIHDDisabled: true}
	// About 62 Anlas on any account, and 27 for the cheaper one.
	const large = `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"1536x1536","steps":40}`
	const cheaper = `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"832x1216","steps":40}`
	opus := func(anlas int, percent float64, negative bool) string {
		return fmt.Sprintf(`{"tier":3,"active":true,"trainingStepsLeft":{"fixedTrainingStepsLeft":0,"purchasedTrainingSteps":%d},"usage":{"percent":%g,"purchasedPercent":0,"isNegative":%t}}`, anlas, percent, negative)
	}
	keySet := func(prefix string, count int) []string {
		keys := make([]string, count)
		for i := range keys {
			keys[i] = prefix + "-" + strconv.Itoa(i)
		}
		return keys
	}
	// sent lists the calls NovelAI got since the first before: each one's
	// key by its index among keys, canvas, steps and n_samples.
	sent := func(keys []string, before int) []string {
		var sent []string
		for _, call := range upstream.recorded()[before:] {
			width, height := call.canvas()
			sent = append(sent, fmt.Sprintf("#%d %dx%d steps %v n %v", slices.Index(keys, strings.TrimPrefix(call.authorization, "Bearer ")), width, height, call.parameter("steps"), call.parameter("n_samples")))
		}
		return sent
	}
	diagnostic := func(run hdRun, code string) string {
		for _, diagnostic := range run.info.ConversionDiagnostics() {
			if diagnostic.Code == code {
				return diagnostic.Message
			}
		}
		return ""
	}
	skippedUntil := func(key string, needed int) string {
		refusal, marked := baseRefused(key)
		require.True(t, marked, key)
		return fmt.Sprintf("the key was out of Anlas until %s (NovelAI refused about %d Anlas)", refusal.until.Format(time.TimeOnly), needed)
	}
	refusedForAMinute := func(key string) bool {
		generationLinesMu.Lock()
		defer generationLinesMu.Unlock()
		_, refused := generationRefused[sha256.Sum256([]byte(key))]
		return refused
	}
	// priced plans the attempt's bill at a low estimate, as the host does with
	// the price table on.
	priced := func(info *relaycommon.RelayInfo) {
		info.Billing = &billingSession{balance: 1 << 40}
		info.PriceData.GroupRatioInfo.GroupRatio = 1
		info.PlanProviderBill(service.ProviderNovelAI, 1e-6, billing_setting.GetNovelAIPricing().MinGroupRatio)
	}
	const requiredLarge = "NovelAI answered 402 (Not enough Anlas. Required: 62, Available: 1)"

	t.Run("a 402 sends the request unchanged to the next key", func(t *testing.T) {
		warnings := captureWarnings(t)
		keys := keySet("pst-fo-next", 3)
		upstream.answerBase(t, keyAnswers(map[string]func(http.ResponseWriter, *http.Request, hdCall){keys[0]: notEnoughAnlas(62, 1)}))
		meta := multiKeyMeta(t, server, 964_101, 0, plain, keys...)
		before := len(upstream.recorded())
		run := runConverted(t, context.Background(), meta, "/v1/images/generations", large, nil)

		require.NoError(t, run.err)
		assert.Equal(t, []string{"#0 1536x1536 steps 40 n 1", "#1 1536x1536 steps 40 n 1"}, sent(keys, before))
		calls := upstream.recorded()[before:]
		assert.Equal(t, calls[0].raw, calls[1].raw, "the same bytes")
		assert.Equal(t, calls[0].header.Get("Content-Length"), calls[1].header.Get("Content-Length"))
		_, images := run.images(t)
		assert.Len(t, images, 1)
		assert.Equal(t, keys[1], run.info.ApiKey)
		assert.Equal(t, 1, run.info.ChannelMultiKeyIndex)
		assert.Equal(t, 1, common.GetContextKeyInt(run.c, constant.ContextKeyChannelMultiKeyIndex), "the admins' log names the key that served")
		refusal, marked := baseRefused(keys[0])
		require.True(t, marked)
		assert.Equal(t, 62, refusal.needed)
		assert.True(t, refusedForAMinute(keys[0]))
		assert.Equal(t, "key #0: "+requiredLarge+"; key #1: served", diagnostic(run, "novelai_key_failover"))
		assert.Empty(t, run.adaptor.ConsumeLogContent(), "the user's log says nothing of keys or Anlas")
		assert.Contains(t, warnings.String(), "NovelAI channel #964101 key #0 cannot pay the request ("+requiredLarge+"), trying another key of the channel")
		assert.NotContains(t, warnings.String(), keys[0], "never the key itself")
		for _, key := range keys {
			assert.True(t, keyIsFree(key))
		}
	})

	t.Run("a key marked out of Anlas is skipped for what it cannot pay", func(t *testing.T) {
		keys := keySet("pst-fo-marked", 3)
		noteBaseRefusal(keys[0], 62, false)
		meta := multiKeyMeta(t, server, 964_102, 0, plain, keys...)
		before := len(upstream.recorded())
		run := runConverted(t, context.Background(), meta, "/v1/images/generations", large, nil)
		require.NoError(t, run.err)
		assert.Equal(t, []string{"#1 1536x1536 steps 40 n 1"}, sent(keys, before), "never sent to the marked key")
		assert.Equal(t, "key #0: skipped: "+skippedUntil(keys[0], 62)+"; key #1: served", diagnostic(run, "novelai_key_failover"))

		before = len(upstream.recorded())
		run = runConverted(t, context.Background(), meta, "/v1/images/generations", cheaper, nil)
		require.NoError(t, run.err)
		assert.Equal(t, []string{"#0 832x1216 steps 40 n 1"}, sent(keys, before), "a cheaper request goes to it")
		assert.Empty(t, diagnostic(run, "novelai_key_failover"))
		_, marked := baseRefused(keys[0])
		assert.False(t, marked, "a paid answer lifts the mark")
	})

	t.Run("an account read short of the request's Anlas skips the key", func(t *testing.T) {
		keys := keySet("pst-fo-read", 2)
		upstream.answerKeySubscriptions(t, map[string]string{keys[0]: opus(5, 40, false), keys[1]: opus(1000, 40, false)})
		meta := multiKeyMeta(t, server, 964_103, 0, plain, keys...)
		reads, before := upstream.reads(), len(upstream.recorded())
		run := runConverted(t, context.Background(), meta, "/v1/images/generations", large, priced)
		require.NoError(t, run.err)
		assert.Equal(t, reads+2, upstream.reads())
		assert.Equal(t, []string{"#1 1536x1536 steps 40 n 1"}, sent(keys, before))
		assert.Equal(t, "key #0: skipped after its account read: the account has 5 Anlas, the request costs about 62; key #1: served", diagnostic(run, "novelai_key_failover"))
		require.True(t, run.info.ProviderBill.Settled)
		assert.Equal(t, int64(1000), run.info.ProviderBill.Detail["account"].(map[string]any)["anlas"], "billed by the account that served it")

		before = len(upstream.recorded())
		run = runConverted(t, context.Background(), meta, "/v1/images/generations", large, priced)
		require.NoError(t, run.err)
		assert.Equal(t, reads+2, upstream.reads(), "the reads stand")
		assert.Equal(t, []string{"#1 1536x1536 steps 40 n 1"}, sent(keys, before))
		assert.Equal(t, "key #0: skipped: the account has 5 Anlas, the request costs about 62; key #1: served", diagnostic(run, "novelai_key_failover"), "skipped before it is held")
	})

	for i, tc := range []struct {
		name     string
		settings dto.ChannelOtherSettings
		message  string
	}{
		{"the built-in message", plain, ""},
		{"the channel's message", dto.ChannelOtherSettings{NovelAIHDDisabled: true, NovelAINoAnlasMessage: "  绘图额度暂时用完了 "}, "绘图额度暂时用完了"},
	} {
		t.Run("no key can pay: the relay's own 503 with "+tc.name, func(t *testing.T) {
			disable := common.AutomaticDisableChannelEnabled
			common.AutomaticDisableChannelEnabled = true
			t.Cleanup(func() { common.AutomaticDisableChannelEnabled = disable })
			keys := keySet("pst-fo-none-"+strconv.Itoa(i), 3)
			upstream.answerBase(t, notEnoughAnlas(62, 1))
			meta := multiKeyMeta(t, server, 964_110+i, 0, tc.settings, keys...)
			before := len(upstream.recorded())
			run := runConverted(t, context.Background(), meta, "/v1/images/generations", large, nil)

			assert.Equal(t, []string{"#0 1536x1536 steps 40 n 1", "#1 1536x1536 steps 40 n 1", "#2 1536x1536 steps 40 n 1"}, sent(keys, before), "each key once")
			var apiErr *types.NewAPIError
			require.ErrorAs(t, run.err, &apiErr)
			assert.Equal(t, http.StatusServiceUnavailable, apiErr.StatusCode)
			assert.Equal(t, types.ErrorCodeServiceQuotaExhausted, apiErr.GetErrorCode())
			want := cmp.Or(tc.message, i18n.T(run.c, i18n.MsgNovelAINoAnlas))
			assert.Equal(t, want, apiErr.Error())
			assert.False(t, types.IsSkipRetryError(apiErr))
			assert.Equal(t, "stop", service.DecideRelayRetry(run.c, apiErr, 0).Action, "no attempt left")
			assert.False(t, service.ShouldDisableChannel(apiErr), "never disables the channel or a key")
			common.SetContextKey(run.c, constant.ContextKeyChannelOtherSetting, dto.ChannelOtherSettings{UpstreamQuotaErrorMaskEnabled: true})
			assert.Nil(t, service.MaskUpstreamQuotaError(run.c, apiErr), "not an upstream balance error")
			for _, key := range keys {
				_, marked := baseRefused(key)
				assert.True(t, marked, key)
				assert.True(t, keyIsFree(key), key)
			}
			diagnostics := run.info.ConversionDiagnostics()
			require.Len(t, diagnostics, 2)
			assert.Equal(t, [2]string{"novelai_key_failover", "attempt 1"}, [2]string{diagnostics[0].Code, diagnostics[0].Path})
			assert.Equal(t, "key #0: "+requiredLarge+"; key #1: "+requiredLarge+"; key #2: "+requiredLarge, diagnostics[0].Message)
			assert.Equal(t, "novelai_no_anlas", diagnostics[1].Code)
		})
	}

	t.Run("with an attempt left the free fallback waits for the last one", func(t *testing.T) {
		keys := keySet("pst-fo-retry", 3)
		upstream.answerBase(t, upstream.opusWithoutAnlas)
		meta := multiKeyMeta(t, server, 964_120, 0, free, keys...)
		common.RetryTimes = 1
		t.Cleanup(func() { common.RetryTimes = savedRetries })
		before := len(upstream.recorded())
		// The relay's loop makes one more attempt after this one.
		run := runConverted(t, context.Background(), meta, "/v1/images/generations", large, func(info *relaycommon.RelayInfo) { info.RetryAttemptsLeft = 1 })

		assert.Equal(t, []string{"#0 1536x1536 steps 40 n 1", "#1 1536x1536 steps 40 n 1", "#2 1536x1536 steps 40 n 1"}, sent(keys, before), "no free call")
		var apiErr *types.NewAPIError
		require.ErrorAs(t, run.err, &apiErr)
		assert.Equal(t, types.ErrorCodeServiceQuotaExhausted, apiErr.GetErrorCode())
		assert.Equal(t, "retry", service.DecideRelayRetry(run.c, apiErr, run.info.RetryAttemptsLeft).Action, "another channel may serve it in full")
		assert.Empty(t, diagnostic(run, "novelai_free_fallback"))
		assert.Contains(t, diagnostic(run, "novelai_no_anlas"), "; another channel may serve it")

		// A failed later attempt keeps its own diagnostic, numbered by the
		// channels the request used: the retry index starts again in each
		// auto group under cross-group retry.
		secondAttempt := func(c *gin.Context) { c.Set("use_channel", []string{"964120", "964120"}) }
		secondAttempt(run.c)
		run.info.RetryIndex = 0
		run.adaptor.noAnlasError(run.c, run.info, false, "a later attempt")
		diagnostics := run.info.ConversionDiagnostics()
		assert.Equal(t, [2]string{"novelai_no_anlas", "free, attempt 2"}, [2]string{diagnostics[len(diagnostics)-1].Code, diagnostics[len(diagnostics)-1].Path})

		// The relay's last attempt lands on the same channel: every key is
		// known not to pay, so the free form goes at once to one of them.
		before = len(upstream.recorded())
		run = runConverted(t, context.Background(), meta, "/v1/images/generations", large, nil, secondAttempt)
		require.NoError(t, run.err)
		assert.Equal(t, []string{"#0 1024x1024 steps 28 n 1"}, sent(keys, before))
		_, images := run.images(t)
		assert.Len(t, images, 1)
		assert.Equal(t, []*common.Message{
			common.NewMessage("Size {{from}} → {{to}}", map[string]any{"from": "1536x1536", "to": "1024x1024"}),
			common.NewMessage("Steps {{from}} → {{to}}", map[string]any{"from": 40, "to": 28}),
		}, run.adaptor.ConsumeLogContent())
		diagnostics = run.info.ConversionDiagnostics()
		require.Len(t, diagnostics, 2)
		assert.Equal(t, [2]string{"novelai_key_failover", "attempt 2"}, [2]string{diagnostics[0].Code, diagnostics[0].Path})
		assert.Equal(t, "key #0: skipped: "+skippedUntil(keys[0], 62)+"; key #1: skipped: "+skippedUntil(keys[1], 62)+"; key #2: skipped: "+skippedUntil(keys[2], 62), diagnostics[0].Message)
		assert.Equal(t, "novelai_free_fallback", diagnostics[1].Code)
	})

	// The server log of a request no key can pay names the key the request
	// holds, and no key when it holds none: the attempt's key index is then
	// the distributor's pick, or left over from a multi-key channel an
	// earlier attempt used.
	t.Run("the server log names the key a request out of Anlas holds, none when it holds none", func(t *testing.T) {
		common.RetryTimes = 1
		t.Cleanup(func() { common.RetryTimes = savedRetries })
		upstream.answerBase(t, notEnoughAnlas(62, 1))
		refused := keySet("pst-fo-log-refused", 3)
		skipped := keySet("pst-fo-log-skipped", 3)
		single := officialMeta(server, "pst-fo-log-single", plain)
		single.ChannelId, single.ChannelMultiKeyIndex = 964_172, 1
		for _, key := range append(skipped, single.ApiKey) {
			noteBaseRefusal(key, 62, false)
		}
		for _, tc := range []struct {
			name    string
			meta    relaycommon.ChannelMeta
			sends   int
			warning string
		}{
			{"every key refused, the last one held", multiKeyMeta(t, server, 964_170, 0, plain, refused...), 3,
				"NovelAI channel #964170 key #2 is out of Anlas and the request cannot be generated without them: " + requiredLarge + "; another channel may serve it"},
			{"every key skipped, the distributor having picked the second", multiKeyMeta(t, server, 964_171, 1, plain, skipped...), 0,
				"NovelAI channel #964171 has no key that can pay the request, which cannot be generated without Anlas: " + skippedUntil(skipped[2], 62) + "; another channel may serve it"},
			{"a single-key channel after a multi-key one", single, 0,
				"NovelAI channel #964172 has no key that can pay the request, which cannot be generated without Anlas: " + skippedUntil(single.ApiKey, 62) + "; another channel may serve it"},
		} {
			warnings := captureWarnings(t)
			before := len(upstream.recorded())
			run := runConverted(t, context.Background(), tc.meta, "/v1/images/generations", large, func(info *relaycommon.RelayInfo) { info.RetryAttemptsLeft = 1 })
			var apiErr *types.NewAPIError
			require.ErrorAs(t, run.err, &apiErr, tc.name)
			assert.Equal(t, types.ErrorCodeServiceQuotaExhausted, apiErr.GetErrorCode(), tc.name)
			assert.Len(t, upstream.recorded()[before:], tc.sends, tc.name)
			assert.Contains(t, warnings.String(), tc.warning, tc.name)
			if tc.sends == 0 {
				assert.NotContains(t, warnings.String(), "is out of Anlas and the request cannot be generated", tc.name)
			}
		}
	})

	// The relay makes no other attempt, whatever the attempts left, when it
	// does not retry the 503 or the channel is pinned: the fallback serves
	// the request on this one.
	for i, tc := range []struct {
		name  string
		setup func(*gin.Context)
	}{
		{"503 is not a retry status", func(*gin.Context) {
			operation_setting.AutomaticRetryStatusCodeRanges = []operation_setting.StatusCodeRange{{Start: 500, End: 502}}
		}},
		{"a pinned channel", func(c *gin.Context) {
			service.GetChannelConstraints(c).AddPin(appdto.ChannelPin{ChannelId: 964_160, Source: appdto.PinSourceToken, Rank: appdto.PinRankToken, RetryMode: appdto.PinRetrySingleAttempt})
		}},
	} {
		t.Run("with an attempt left the free fallback serves when the relay will not retry: "+tc.name, func(t *testing.T) {
			ranges := operation_setting.AutomaticRetryStatusCodeRanges
			t.Cleanup(func() { operation_setting.AutomaticRetryStatusCodeRanges = ranges })
			keys := keySet("pst-fo-stop-"+strconv.Itoa(i), 2)
			upstream.answerBase(t, upstream.opusWithoutAnlas)
			meta := multiKeyMeta(t, server, 964_160+i, 0, free, keys...)
			common.RetryTimes = 1
			t.Cleanup(func() { common.RetryTimes = savedRetries })
			before := len(upstream.recorded())
			run := runConverted(t, context.Background(), meta, "/v1/images/generations", large, func(info *relaycommon.RelayInfo) { info.RetryAttemptsLeft = 1 }, tc.setup)
			require.NoError(t, run.err)
			assert.Equal(t, []string{"#0 1536x1536 steps 40 n 1", "#1 1536x1536 steps 40 n 1", "#1 1024x1024 steps 28 n 1"}, sent(keys, before))
			assert.NotEmpty(t, diagnostic(run, "novelai_free_fallback"))
		})
	}

	t.Run("on the last attempt the free fallback comes after every key", func(t *testing.T) {
		keys := keySet("pst-fo-last", 3)
		upstream.answerBase(t, upstream.opusWithoutAnlas)
		meta := multiKeyMeta(t, server, 964_121, 0, free, keys...)
		before := len(upstream.recorded())
		run := runConverted(t, context.Background(), meta, "/v1/images/generations", large, nil)
		require.NoError(t, run.err)
		assert.Equal(t, []string{"#0 1536x1536 steps 40 n 1", "#1 1536x1536 steps 40 n 1", "#2 1536x1536 steps 40 n 1", "#2 1024x1024 steps 28 n 1"}, sent(keys, before))
		assert.Equal(t, keys[2], run.info.ApiKey, "the last key that refused")
		_, images := run.images(t)
		assert.Len(t, images, 1)
		assert.NotEmpty(t, diagnostic(run, "novelai_free_fallback"))
	})

	t.Run("the free fallback goes to a key whose account makes the free form", func(t *testing.T) {
		keys := keySet("pst-fo-v5", 2)
		// The first key's read shows Anlas NovelAI no longer has; the second
		// has neither Anlas nor its V5 allowance left.
		upstream.answerKeySubscriptions(t, map[string]string{keys[0]: opus(1000, 50, false), keys[1]: opus(0, 0, true)})
		upstream.answerBase(t, keyAnswers(map[string]func(http.ResponseWriter, *http.Request, hdCall){keys[0]: upstream.opusWithoutAnlas, keys[1]: upstream.refuseAll}))
		meta := multiKeyMeta(t, server, 964_122, 0, free, keys...)
		reads, before := upstream.reads(), len(upstream.recorded())
		run := runConverted(t, context.Background(), meta, "/v1/images/generations", `{"model":"nai-diffusion-5-full","prompt":"1girl","size":"1536x1536"}`, priced)
		require.NoError(t, run.err)
		assert.Equal(t, []string{"#0 1536x1536 steps 28 n 1", "#0 1024x1024 steps 28 n 1"}, sent(keys, before), "nothing sent to the second key")
		assert.Equal(t, reads+2, upstream.reads())
		assert.Contains(t, diagnostic(run, "novelai_key_failover"), "; key #1: skipped after its account read: the account has 0 Anlas")
		bill := run.info.ProviderBill
		require.True(t, bill.Settled)
		assert.Equal(t, true, bill.Detail["free_fallback"])
		assert.Equal(t, 50.0, bill.Detail["account"].(map[string]any)["usage_percent"], "billed by the first key's account")
		assert.Equal(t, "v5_long_image", bill.Detail["class"])

		// Every key skipped from its stored read: the fallback passes over the
		// first key, whose V5 allowance is used up, for the one whose account
		// makes the free form.
		keys = keySet("pst-fo-v5-stored", 2)
		upstream.answerKeySubscriptions(t, map[string]string{keys[0]: opus(0, 0, true), keys[1]: opus(0, 50, false)})
		upstream.answerBase(t, upstream.opusWithoutAnlas)
		meta = multiKeyMeta(t, server, 964_133, 0, free, keys...)
		runConverted(t, context.Background(), meta, "/v1/images/generations", `{"model":"nai-diffusion-5-full","prompt":"1girl","size":"1536x1536"}`, priced)
		before = len(upstream.recorded())
		run = runConverted(t, context.Background(), meta, "/v1/images/generations", `{"model":"nai-diffusion-5-full","prompt":"1girl","size":"1536x1536"}`, priced)
		require.NoError(t, run.err)
		assert.Equal(t, []string{"#1 1024x1024 steps 28 n 1"}, sent(keys, before), "nothing sent to the first key")
		assert.Equal(t, keys[1], run.info.ApiKey)
		assert.Contains(t, diagnostic(run, "novelai_key_failover"), "key #0: skipped: the account has 0 Anlas")
		require.True(t, run.info.ProviderBill.Settled)
		assert.Equal(t, true, run.info.ProviderBill.Detail["free_fallback"])
	})

	t.Run("NovelAI's other answers end the attempt as before", func(t *testing.T) {
		keys := keySet("pst-fo-other", 3)
		upstream.answerBase(t, keyAnswers(map[string]func(http.ResponseWriter, *http.Request, hdCall){
			keys[0]: notEnoughAnlas(62, 1),
			keys[1]: hdAnswer(http.StatusTooManyRequests, "application/json", []byte(`{"statusCode":429,"message":"Concurrent generation is locked"}`)),
		}))
		meta := multiKeyMeta(t, server, 964_123, 0, plain, keys...)
		before := len(upstream.recorded())
		run := runConverted(t, context.Background(), meta, "/v1/images/generations", large, nil)
		require.NoError(t, run.err)
		assert.Equal(t, http.StatusTooManyRequests, run.resp.StatusCode, "the relay takes NovelAI's 429")
		assert.Equal(t, []string{"#0 1536x1536 steps 40 n 1", "#1 1536x1536 steps 40 n 1"}, sent(keys, before))
		assert.Equal(t, "key #0: "+requiredLarge+"; key #1: NovelAI answered 429", diagnostic(run, "novelai_key_failover"))
		for _, key := range keys {
			assert.True(t, keyIsFree(key), key)
		}
	})

	t.Run("every other key's line full: the busy 429", func(t *testing.T) {
		keys := keySet("pst-fo-full", 3)
		upstream.answerBase(t, keyAnswers(map[string]func(http.ResponseWriter, *http.Request, hdCall){keys[0]: notEnoughAnlas(62, 1)}))
		t.Cleanup(occupy(t, keys[1], 1))
		t.Cleanup(occupy(t, keys[2], 1))
		settings := plain
		settings.NovelAIQueueLimit = common.GetPointer(1)
		meta := multiKeyMeta(t, server, 964_124, 0, settings, keys...)
		before := len(upstream.recorded())
		run := runConverted(t, context.Background(), meta, "/v1/images/generations", large, nil)
		var apiErr *types.NewAPIError
		require.ErrorAs(t, run.err, &apiErr)
		assert.Equal(t, http.StatusTooManyRequests, apiErr.StatusCode)
		assert.Equal(t, types.ErrorCodeNovelAIKeyBusy, apiErr.GetErrorCode())
		assert.False(t, types.IsSkipRetryError(apiErr), "another channel may take it")
		assert.Equal(t, []string{"#0 1536x1536 steps 40 n 1"}, sent(keys, before))
		assert.True(t, keyIsFree(keys[0]), "released before the other lines")
		assert.Equal(t, []int{1, 1}, []int{waitingFor(keys[1]), waitingFor(keys[2])})
		assert.Equal(t, "key #0: "+requiredLarge, diagnostic(run, "novelai_key_failover"))
	})

	t.Run("every other key's line full on the last attempt: the free fallback on the key that refused", func(t *testing.T) {
		keys := keySet("pst-fo-full-free", 2)
		upstream.answerBase(t, keyAnswers(map[string]func(http.ResponseWriter, *http.Request, hdCall){keys[0]: upstream.opusWithoutAnlas}))
		t.Cleanup(occupy(t, keys[1], 1))
		settings := free
		settings.NovelAIQueueLimit = common.GetPointer(1)
		meta := multiKeyMeta(t, server, 964_134, 0, settings, keys...)
		before := len(upstream.recorded())
		run := runConverted(t, context.Background(), meta, "/v1/images/generations", large, nil)
		require.NoError(t, run.err)
		assert.Equal(t, []string{"#0 1536x1536 steps 40 n 1", "#0 1024x1024 steps 28 n 1"}, sent(keys, before))
		assert.NotEmpty(t, diagnostic(run, "novelai_free_fallback"))
		assert.Equal(t, 1, waitingFor(keys[1]), "never queued for the busy key")

		// With an attempt left the busy 429 goes to the relay's retry.
		keys = keySet("pst-fo-full-retry", 2)
		upstream.answerBase(t, keyAnswers(map[string]func(http.ResponseWriter, *http.Request, hdCall){keys[0]: upstream.opusWithoutAnlas}))
		t.Cleanup(occupy(t, keys[1], 1))
		meta = multiKeyMeta(t, server, 964_135, 0, settings, keys...)
		common.RetryTimes = 1
		t.Cleanup(func() { common.RetryTimes = savedRetries })
		run = runConverted(t, context.Background(), meta, "/v1/images/generations", large, func(info *relaycommon.RelayInfo) { info.RetryAttemptsLeft = 1 })
		var apiErr *types.NewAPIError
		require.ErrorAs(t, run.err, &apiErr)
		assert.Equal(t, types.ErrorCodeNovelAIKeyBusy, apiErr.GetErrorCode())
	})

	// The keys that refused the request in the attempt are not offered to it
	// again: on the relay's last attempt, with the fallback off, the request
	// fails with the no-Anlas 503 at once, whatever the lines of the keys.
	t.Run("on the last attempt a request every key refused waits in no line again", func(t *testing.T) {
		keys := keySet("pst-fo-rehold", 3)
		onSecond, gate := make(chan struct{}), make(chan struct{})
		upstream.answerBase(t, func(w http.ResponseWriter, r *http.Request, call hdCall) {
			if strings.TrimPrefix(call.authorization, "Bearer ") == keys[1] {
				close(onSecond)
				<-gate
			}
			notEnoughAnlas(62, 1)(w, r, call)
		})
		settings := plain
		settings.NovelAIQueueLimit = common.GetPointer(10)
		meta := multiKeyMeta(t, server, 964_136, 0, settings, keys...)
		// Another request generates on the third key.
		t.Cleanup(occupy(t, keys[2], 0))
		done := make(chan hdRun, 1)
		before := len(upstream.recorded())
		go func() { done <- runConverted(t, context.Background(), meta, "/v1/images/generations", large, nil) }()
		<-onSecond
		// While the second key has it, the request on the third key gets
		// NovelAI's 402, another request takes the first key and one waits
		// for the second.
		noteBaseRefusal(keys[2], 62, false)
		t.Cleanup(occupy(t, keys[0], 0))
		waiter, err := enterGenerationLine([]generationKey{{key: keys[1]}}, nil, 0, "", dto.NovelAIQueueLimitMax)
		require.NoError(t, err)
		close(gate)
		var run hdRun
		select {
		case run = <-done:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "the request queued again")
		}
		var apiErr *types.NewAPIError
		require.ErrorAs(t, run.err, &apiErr)
		assert.Equal(t, http.StatusServiceUnavailable, apiErr.StatusCode)
		assert.Equal(t, types.ErrorCodeServiceQuotaExhausted, apiErr.GetErrorCode())
		assert.Equal(t, []string{"#0 1536x1536 steps 40 n 1", "#1 1536x1536 steps 40 n 1"}, sent(keys, before))
		assert.Equal(t, "key #0: "+requiredLarge+"; key #1: "+requiredLarge+"; key #2: skipped: "+skippedUntil(keys[2], 62), diagnostic(run, "novelai_key_failover"))
		assert.Equal(t, []int{0, 0}, []int{waitingFor(keys[0]), waitingFor(keys[2])})
		release, err := waiter.wait(context.Background(), time.Now().Add(time.Second))
		require.NoError(t, err)
		release()
	})

	t.Run("a reader opened for another key is closed when the free form serves", func(t *testing.T) {
		keys := keySet("pst-fo-reader", 2)
		// The first key's account is not Opus: no free form there.
		upstream.answerKeySubscriptions(t, map[string]string{keys[0]: `{"tier":1,"active":true,"trainingStepsLeft":{"fixedTrainingStepsLeft":0,"purchasedTrainingSteps":1000}}`, keys[1]: opus(0, 50, false)})
		upstream.answerBase(t, keyAnswers(map[string]func(http.ResponseWriter, *http.Request, hdCall){keys[0]: notEnoughAnlas(62, 1), keys[1]: upstream.opusWithoutAnlas}))
		noteBaseRefusal(keys[1], 62, false)
		meta := multiKeyMeta(t, server, 964_137, 0, free, keys...)
		var body *countedBody
		before := len(upstream.recorded())
		run := runConverted(t, context.Background(), meta, "/v1/images/generations", large, nil, func(c *gin.Context) {
			body = &countedBody{}
			c.Set(countedBodyKey, body)
		})
		require.NoError(t, run.err)
		assert.Equal(t, []string{"#0 1536x1536 steps 40 n 1", "#1 1024x1024 steps 28 n 1"}, sent(keys, before))
		require.NotNil(t, body.ReplayableBody)
		assert.Equal(t, body.opened.Load(), body.closed.Load(), "every reader opened is closed")
	})

	// A forwarder in front of several accounts gets the same failover from
	// the distributor's pick on, without marks or account reads.
	t.Run("a forwarder's 402 goes to the channel's next key", func(t *testing.T) {
		keys := keySet("pst-fo-forwarder", 3)
		upstream.answerBase(t, keyAnswers(map[string]func(http.ResponseWriter, *http.Request, hdCall){keys[2]: notEnoughAnlas(62, 1)}))
		meta := multiKeyMeta(t, server, 964_138, 2, plain, keys...)
		meta.ChannelBaseUrl, meta.ChannelSetting = server.URL, dto.ChannelSettings{}
		for range 2 {
			before := len(upstream.recorded())
			run := runConverted(t, context.Background(), meta, "/v1/images/generations", large, nil)
			require.NoError(t, run.err)
			assert.Equal(t, []string{"#2 1536x1536 steps 40 n 1", "#0 1536x1536 steps 40 n 1"}, sent(keys, before), "from the pick on, every time")
			assert.Equal(t, "key #2: "+requiredLarge+"; key #0: served", diagnostic(run, "novelai_key_failover"))
			_, marked := baseRefused(keys[2])
			assert.False(t, marked)
		}
	})

	t.Run("a client that leaves while waiting for the next key", func(t *testing.T) {
		keys := keySet("pst-fo-left", 3)
		upstream.answerBase(t, keyAnswers(map[string]func(http.ResponseWriter, *http.Request, hdCall){keys[0]: notEnoughAnlas(62, 1)}))
		t.Cleanup(occupy(t, keys[1], 0))
		t.Cleanup(occupy(t, keys[2], 0))
		meta := multiKeyMeta(t, server, 964_125, 0, plain, keys...)
		ctx, leave := context.WithCancel(context.Background())
		defer leave()
		before := len(upstream.recorded())
		done := make(chan hdRun, 1)
		go func() { done <- runConverted(t, ctx, meta, "/v1/images/generations", large, nil) }()
		require.Eventually(t, func() bool { return waitingFor(keys[1])+waitingFor(keys[2]) == 1 }, 5*time.Second, 5*time.Millisecond, "waiting for the next key")
		leave()
		var run hdRun
		select {
		case run = <-done:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "the request kept waiting")
		}
		var apiErr *types.NewAPIError
		require.ErrorAs(t, run.err, &apiErr)
		assert.Equal(t, types.ErrorCodeDoRequestFailed, apiErr.GetErrorCode())
		assert.Equal(t, context.Canceled.Error(), apiErr.Error())
		assert.False(t, types.IsSkipRetryError(apiErr), "nothing reached NovelAI on the next key")
		assert.Equal(t, []string{"#0 1536x1536 steps 40 n 1"}, sent(keys, before))
		assert.Equal(t, []int{0, 0}, []int{waitingFor(keys[1]), waitingFor(keys[2])}, "it left the line")
		assert.True(t, keyIsFree(keys[0]))
	})

	t.Run("a send that may have reached NovelAI is final", func(t *testing.T) {
		keys := keySet("pst-fo-cut", 3)
		upstream.answerBase(t, keyAnswers(map[string]func(http.ResponseWriter, *http.Request, hdCall){keys[0]: func(w http.ResponseWriter, _ *http.Request, _ hdCall) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if assert.NoError(t, err) {
				_ = conn.Close()
			}
		}}))
		meta := multiKeyMeta(t, server, 964_126, 0, plain, keys...)
		before := len(upstream.recorded())
		run := runConverted(t, context.Background(), meta, "/v1/images/generations", large, nil)
		var apiErr *types.NewAPIError
		require.ErrorAs(t, run.err, &apiErr)
		assert.True(t, types.IsSkipRetryError(apiErr), "NovelAI may have generated it")
		assert.Equal(t, []string{"#0 1536x1536 steps 40 n 1"}, sent(keys, before))
		assert.True(t, keyIsFree(keys[0]))
	})

	t.Run("the native routes send the client's bytes to the next key", func(t *testing.T) {
		upstream.answerBase(t, func(w http.ResponseWriter, r *http.Request, call hdCall) {
			switch {
			case strings.HasSuffix(call.authorization, "-0"):
				notEnoughAnlas(62, 1)(w, r, call)
			case call.path == generateImageStreamPath:
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "event: final\ndata: {\"event_type\":\"final\",\"samp_ix\":0,\"image\":\"aGk=\"}\n\n")
			default:
				hdAnswered(w, r, call)
			}
		})
		var form bytes.Buffer
		writer := multipart.NewWriter(&form)
		part, err := writer.CreateFormFile("request", "blob")
		require.NoError(t, err)
		_, err = part.Write([]byte(`{"input":"a fox","model":"nai-diffusion-4-5-full","action":"generate","parameters":{"width":1536,"height":1536,"steps":40}}`))
		require.NoError(t, err)
		require.NoError(t, writer.Close())
		for _, tc := range []struct {
			name, contentType string
			mode              int
			body              []byte
		}{
			{"a form", writer.FormDataContentType(), relayconstant.RelayModeNovelAIGenerateImage, form.Bytes()},
			{"a stream", "application/json", relayconstant.RelayModeNovelAIGenerateImageStream,
				[]byte(`{"input":"a fox","model":"nai-diffusion-4-5-full","action":"generate","parameters":{"width":1536,"height":1536,"steps":40,"stream":"sse"}}`)},
		} {
			keys := keySet("pst-fo-native-"+strconv.Itoa(tc.mode), 2)
			meta := multiKeyMeta(t, server, 964_140+tc.mode, 0, dto.ChannelOtherSettings{}, keys...)
			before := len(upstream.recorded())
			run := runNative(t, meta, tc.mode, http.Header{"Content-Type": {tc.contentType}}, tc.body, 1)
			require.NoError(t, run.err, tc.name)
			require.Nil(t, run.apiErr, tc.name)
			calls := upstream.recorded()[before:]
			require.Len(t, calls, 2, tc.name)
			for i, call := range calls {
				assert.Equal(t, tc.body, call.raw, "%s: call %d sends the client's bytes", tc.name, i)
				assert.Equal(t, tc.contentType, call.contentType, tc.name)
				assert.Equal(t, "Bearer "+keys[i], call.authorization, tc.name)
			}
			assert.Equal(t, keys[1], run.info.ApiKey, tc.name)
			assert.Equal(t, 1, run.info.SettledImageCount(), tc.name)
		}
	})

	t.Run("an edit goes with its image and mask", func(t *testing.T) {
		keys := keySet("pst-fo-edit", 2)
		upstream.answerBase(t, keyAnswers(map[string]func(http.ResponseWriter, *http.Request, hdCall){keys[0]: notEnoughAnlas(62, 1)}))
		meta := multiKeyMeta(t, server, 964_128, 0, plain, keys...)
		dataURL := func(data []byte) string { return "data:image/png;base64," + base64.StdEncoding.EncodeToString(data) }
		source := dataURL(testImage(96, 96, solid(color.NRGBA{R: 200, G: 80, B: 40, A: 255})))
		mask := dataURL(testImage(96, 96, func(x, _ int) color.Color {
			if x < 48 {
				return color.NRGBA{}
			}
			return color.NRGBA{A: 255}
		}))
		before := len(upstream.recorded())
		run := runConverted(t, context.Background(), meta, "/v1/images/edits", `{"model":"nai-diffusion-4-5-full","prompt":"a red scarf","size":"1536x1536","image":"`+source+`","mask":"`+mask+`"}`, nil)
		require.NoError(t, run.err)
		calls := upstream.recorded()[before:]
		require.Len(t, calls, 2)
		assert.Equal(t, calls[0].raw, calls[1].raw)
		assert.Equal(t, ActionInfill, calls[1].body["action"])
		assert.NotEmpty(t, calls[1].parameter("image"))
		assert.NotEmpty(t, calls[1].parameter("mask"))
		assert.Equal(t, "Bearer "+keys[1], calls[1].authorization)
		_, images := run.images(t)
		assert.Len(t, images, 1)
	})

	t.Run("a request for several images moves as one call", func(t *testing.T) {
		keys := keySet("pst-fo-n", 3)
		upstream.answerBase(t, keyAnswers(map[string]func(http.ResponseWriter, *http.Request, hdCall){keys[0]: notEnoughAnlas(40, 1)}))
		meta := multiKeyMeta(t, server, 964_129, 0, plain, keys...)
		before := len(upstream.recorded())
		run := runConverted(t, context.Background(), meta, "/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"832x1216","n":2}`, nil)
		require.NoError(t, run.err)
		assert.Equal(t, []string{"#0 832x1216 steps 28 n 2", "#1 832x1216 steps 28 n 2"}, sent(keys, before))
		_, images := run.images(t)
		assert.Len(t, images, 2)
		assert.Equal(t, 2, run.info.SettledImageCount())

		// No key pays: the free fallback makes every image on the last key.
		upstream.answerBase(t, upstream.opusWithoutAnlas)
		keys = keySet("pst-fo-n-free", 3)
		meta = multiKeyMeta(t, server, 964_130, 0, free, keys...)
		before = len(upstream.recorded())
		run = runConverted(t, context.Background(), meta, "/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"832x1216","n":2,"seed":42}`, nil)
		require.NoError(t, run.err)
		assert.Equal(t, []string{"#0 832x1216 steps 28 n 2", "#1 832x1216 steps 28 n 2", "#2 832x1216 steps 28 n 2", "#2 832x1216 steps 28 n 1", "#2 832x1216 steps 28 n 1"}, sent(keys, before))
		calls := upstream.recorded()[before:]
		assert.Equal(t, []any{42.0, 43.0}, []any{calls[3].parameter("seed"), calls[4].parameter("seed")})
		_, images = run.images(t)
		assert.Len(t, images, 2)
	})

	t.Run("HD runs on the key that served", func(t *testing.T) {
		keys := keySet("pst-fo-hd", 2)
		// HD is blocked on the first key, whose read is short of it: the
		// reservation is raised for it before the second key's send.
		upstream.answerKeySubscriptions(t, map[string]string{keys[0]: opus(5, 40, false), keys[1]: opus(1000, 40, false)})
		upstream.answerBase(t, keyAnswers(map[string]func(http.ResponseWriter, *http.Request, hdCall){keys[0]: notEnoughAnlas(20, 1)}))
		meta := multiKeyMeta(t, server, 964_131, 0, dto.ChannelOtherSettings{}, keys...)
		before := len(upstream.recorded())
		run := runConverted(t, context.Background(), meta, "/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"832x1216","hd":true}`, priced)
		require.NoError(t, run.err)
		calls := upstream.recorded()[before:]
		require.Len(t, calls, 3, "two base calls and the enhance")
		assert.Equal(t, ActionImg2Img, calls[2].body["action"])
		assert.Equal(t, "Bearer "+keys[1], calls[2].authorization)
		_, images := run.images(t)
		assert.Len(t, images, 1)
		bill := run.info.ProviderBill
		require.True(t, bill.Settled)
		kinds := map[string]int{}
		for _, item := range bill.Items {
			kinds[item.Kind] += item.Count
		}
		assert.Equal(t, map[string]int{"unlimited_image": 1, "hd": 1}, kinds)
		assert.True(t, bill.ActualUSD().LessThanOrEqual(bill.ReservedAmount()), "the reservation covers HD")
	})

	// V5 within the free limits: free on an Opus account with its V5
	// allowance, 30 Anlas on one without.
	const v5 = `{"model":"nai-diffusion-5-full","prompt":"1girl","size":"1024x1024","steps":28}`
	const putOff = "the call costs Anlas on its account, so it goes after the keys that may generate it free"
	usedUp, allowance := opus(1000, 0, true), opus(0, 50, false)
	// read lists the account reads since the first before, each by its
	// key's index among keys.
	read := func(keys []string, before int) []int {
		upstream.mu.Lock()
		defer upstream.mu.Unlock()
		var read []int
		for _, key := range upstream.readKeys[before:] {
			read = append(read, slices.Index(keys, key))
		}
		return read
	}
	billed := func(run hdRun) map[string]int {
		bill := run.info.ProviderBill
		require.True(t, bill.Settled)
		kinds := map[string]int{}
		for _, item := range bill.Items {
			kinds[item.Kind] += item.Count
		}
		return kinds
	}

	t.Run("a key whose read shows the call costing Anlas waits for the keys that may generate it free", func(t *testing.T) {
		const refusal = "NovelAI answered 402 (Not enough Anlas. Required: 30, Available: 0)"
		for i, tc := range []struct {
			name     string
			accounts []string
			pick     int
			// refused are the keys that answer the base generation with
			// NovelAI's 402.
			refused []int
			// expired reads stand no time: every key ranks as not read.
			expired bool
			read    []int
			sent    []string
			// served is the key that served, -1 for the no-Anlas 503.
			served   int
			kinds    map[string]int
			failover string
		}{
			{"no read stands, the distributor picked a key without the V5 allowance: free on the next key",
				[]string{usedUp, allowance, opus(1000, 50, false)}, 0, nil, false, []int{0, 1}, []string{"#1 1024x1024 steps 28 n 1"}, 1,
				map[string]int{"v5_long_image": 1}, "key #0: " + putOff + "; key #1: served"},
			{"free on the pick: no other key is read",
				[]string{usedUp, allowance}, 1, nil, false, []int{1}, []string{"#1 1024x1024 steps 28 n 1"}, 1,
				map[string]int{"v5_long_image": 1}, ""},
			{"the allowance used up on every key: paid as asked on the first, each key read once",
				[]string{usedUp, usedUp, usedUp}, 0, nil, true, []int{0, 1, 2}, []string{"#0 1024x1024 steps 28 n 1"}, 0,
				map[string]int{"full_price_image": 1}, "key #0: " + putOff + "; key #1: " + putOff + "; key #2: " + putOff + "; key #0: served"},
			{"NovelAI's 402 on the key whose read showed it free: paid as asked on the key put off",
				[]string{usedUp, allowance}, 0, []int{1}, false, []int{0, 1}, []string{"#1 1024x1024 steps 28 n 1", "#0 1024x1024 steps 28 n 1"}, 0,
				map[string]int{"full_price_image": 1}, "key #0: " + putOff + "; key #1: " + refusal + "; key #0: served"},
			{"NovelAI's 402 on the first key put off: the next one",
				[]string{usedUp, usedUp}, 0, []int{0}, false, []int{0, 1}, []string{"#0 1024x1024 steps 28 n 1", "#1 1024x1024 steps 28 n 1"}, 1,
				map[string]int{"full_price_image": 1}, "key #0: " + putOff + "; key #1: " + putOff + "; key #0: " + refusal + "; key #1: served"},
			{"NovelAI's 402 on every key put off: each sent the request once, then the no-Anlas 503",
				[]string{usedUp, usedUp}, 0, []int{0, 1}, false, []int{0, 1}, []string{"#0 1024x1024 steps 28 n 1", "#1 1024x1024 steps 28 n 1"}, -1,
				nil, "key #0: " + putOff + "; key #1: " + putOff + "; key #0: " + refusal + "; key #1: " + refusal},
		} {
			ttl := accountTTL
			if tc.expired {
				accountTTL = 0
			}
			keys := keySet("pst-fo-3a-"+strconv.Itoa(i), len(tc.accounts))
			subscriptions := map[string]string{}
			for j, key := range keys {
				subscriptions[key] = tc.accounts[j]
			}
			upstream.answerKeySubscriptions(t, subscriptions)
			answers := map[string]func(http.ResponseWriter, *http.Request, hdCall){}
			for _, j := range tc.refused {
				answers[keys[j]] = notEnoughAnlas(30, 0)
			}
			upstream.answerBase(t, keyAnswers(answers))
			meta := multiKeyMeta(t, server, 964_190+i, tc.pick, plain, keys...)
			reads, before := upstream.reads(), len(upstream.recorded())
			run := runConverted(t, context.Background(), meta, "/v1/images/generations", v5, priced)
			accountTTL = ttl

			assert.Equal(t, tc.read, read(keys, reads), tc.name)
			assert.Equal(t, tc.sent, sent(keys, before), tc.name)
			assert.Equal(t, tc.failover, diagnostic(run, "novelai_key_failover"), tc.name)
			for _, key := range keys {
				assert.True(t, keyIsFree(key), tc.name)
			}
			if tc.served < 0 {
				var apiErr *types.NewAPIError
				require.ErrorAs(t, run.err, &apiErr, tc.name)
				assert.Equal(t, types.ErrorCodeServiceQuotaExhausted, apiErr.GetErrorCode(), tc.name)
				continue
			}
			require.NoError(t, run.err, tc.name)
			assert.Equal(t, keys[tc.served], run.info.ApiKey, tc.name)
			assert.Equal(t, tc.kinds, billed(run), "%s: billed by the key that served", tc.name)
		}
	})

	t.Run("the key that may generate it free busy: the request waits in its line; full: paid at once", func(t *testing.T) {
		keys := keySet("pst-fo-3a-busy", 2)
		upstream.answerKeySubscriptions(t, map[string]string{keys[0]: usedUp, keys[1]: allowance})
		upstream.answerBase(t, hdAnswered)
		giveUp := sync.OnceFunc(occupy(t, keys[1], 0))
		t.Cleanup(giveUp)
		meta := multiKeyMeta(t, server, 964_185, 0, plain, keys...)
		reads, before := upstream.reads(), len(upstream.recorded())
		done := make(chan hdRun, 1)
		go func() { done <- runConverted(t, context.Background(), meta, "/v1/images/generations", v5, priced) }()
		require.Eventually(t, func() bool { return waitingFor(keys[1]) == 1 }, 5*time.Second, 5*time.Millisecond, "waiting for the key that may generate it free")
		assert.True(t, keyIsFree(keys[0]), "the key put off is released while the request waits")
		giveUp()
		var run hdRun
		select {
		case run = <-done:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "the request kept waiting")
		}
		require.NoError(t, run.err)
		assert.Equal(t, []int{0, 1}, read(keys, reads))
		assert.Equal(t, []string{"#1 1024x1024 steps 28 n 1"}, sent(keys, before))
		assert.Equal(t, map[string]int{"v5_long_image": 1}, billed(run))
		assert.Equal(t, "key #0: "+putOff+"; key #1: served", diagnostic(run, "novelai_key_failover"))

		keys = keySet("pst-fo-3a-full", 2)
		upstream.answerKeySubscriptions(t, map[string]string{keys[0]: usedUp, keys[1]: allowance})
		t.Cleanup(occupy(t, keys[1], 1))
		settings := plain
		settings.NovelAIQueueLimit = common.GetPointer(1)
		meta = multiKeyMeta(t, server, 964_186, 0, settings, keys...)
		reads, before = upstream.reads(), len(upstream.recorded())
		run = runConverted(t, context.Background(), meta, "/v1/images/generations", v5, priced)
		require.NoError(t, run.err)
		assert.Equal(t, []int{0}, read(keys, reads), "the key with a full line is not read")
		assert.Equal(t, []string{"#0 1024x1024 steps 28 n 1"}, sent(keys, before), "never released")
		assert.Equal(t, 1, waitingFor(keys[1]))
		assert.Equal(t, map[string]int{"full_price_image": 1}, billed(run))
		assert.Empty(t, diagnostic(run, "novelai_key_failover"))
	})

	for i, during := range []string{"its wait for", "its account read of"} {
		t.Run("a client that leaves during "+during+" the key that may generate it free", func(t *testing.T) {
			keys := keySet("pst-fo-3a-left-"+strconv.Itoa(i), 2)
			upstream.answerKeySubscriptions(t, map[string]string{keys[0]: usedUp, keys[1]: allowance})
			upstream.answerBase(t, hdAnswered)
			probing := func() bool { return waitingFor(keys[1]) == 1 }
			if i == 0 {
				t.Cleanup(occupy(t, keys[1], 0))
			} else {
				reading := make(chan struct{})
				upstream.mu.Lock()
				upstream.onRead = func(r *http.Request, key string) {
					if key != keys[1] {
						return
					}
					close(reading)
					select {
					case <-r.Context().Done():
					case <-time.After(10 * time.Second):
					}
				}
				upstream.mu.Unlock()
				t.Cleanup(func() {
					upstream.mu.Lock()
					upstream.onRead = nil
					upstream.mu.Unlock()
				})
				probing = func() bool {
					select {
					case <-reading:
						return true
					default:
						return false
					}
				}
			}
			meta := multiKeyMeta(t, server, 964_187+i, 0, plain, keys...)
			ctx, leave := context.WithCancel(context.Background())
			defer leave()
			before := len(upstream.recorded())
			done := make(chan hdRun, 1)
			go func() { done <- runConverted(t, ctx, meta, "/v1/images/generations", v5, priced) }()
			require.Eventually(t, probing, 5*time.Second, 5*time.Millisecond, "probing the other key")
			leave()
			var run hdRun
			select {
			case run = <-done:
			case <-time.After(5 * time.Second):
				require.FailNow(t, "the request kept going")
			}
			var apiErr *types.NewAPIError
			require.ErrorAs(t, run.err, &apiErr)
			assert.Equal(t, types.ErrorCodeDoRequestFailed, apiErr.GetErrorCode())
			assert.Equal(t, context.Canceled.Error(), apiErr.Error())
			assert.False(t, types.IsSkipRetryError(apiErr), "nothing reached NovelAI")
			assert.Empty(t, sent(keys, before))
			assert.Equal(t, "key #0: "+putOff, diagnostic(run, "novelai_key_failover"))
			assert.True(t, keyIsFree(keys[0]))
			if i == 0 {
				assert.Equal(t, 0, waitingFor(keys[1]), "it left the line")
			} else {
				assert.True(t, keyIsFree(keys[1]))
			}
		})
	}
}

// A token that uses the free allowance only has its request turned into the
// free form before anything is sent (a canvas within 1,048,576 pixels at
// about its aspect ratio, at most 28 steps, one image a call, no HD, Enhance
// Max or upscale), sent only to keys whose account generates it free, and
// each image billed at its image price; a request within the free limits
// goes as it is. A key whose standing read cannot make it free is skipped, a
// key not read is read first, and NovelAI's 402 to the free form moves the
// request to the next key, never to a paid form. A request no key can
// generate free fails with new-api's own 503 in the user's language (for V5
// with about when the allowance is back); one that needs Anlas whatever
// happens fails at once with a 400 saying why. Nothing is billed for a
// refusal, and no key is left held.
func TestFreeOnlyGeneratesWithinTheFreeAllowance(t *testing.T) {
	resetGenerationQueue(t)
	resetUpscale(t)
	resetFree(t)
	billing_setting.ResetNovelAIPricingForTest()
	t.Cleanup(billing_setting.ResetNovelAIPricingForTest)
	pricing := billing_setting.GetNovelAIPricing()
	upstream, server := newHDUpstream(t)
	upstream.answerBase(t, hdAnswered)
	opus := func(percent float64, negative bool, secondsPerPercent float64) string {
		return fmt.Sprintf(`{"tier":3,"active":true,"trainingStepsLeft":{"fixedTrainingStepsLeft":0,"purchasedTrainingSteps":500},"usage":{"percent":%g,"purchasedPercent":0,"isNegative":%t,"timeUntilNextPercent":%g}}`, percent, negative, secondsPerPercent)
	}
	const scroll = `{"tier":2,"active":true,"trainingStepsLeft":{"fixedTrainingStepsLeft":0,"purchasedTrainingSteps":500}}`
	keySet := func(prefix string, count int) []string {
		keys := make([]string, count)
		for i := range keys {
			keys[i] = prefix + "-" + strconv.Itoa(i)
		}
		return keys
	}
	sent := func(keys []string, before int) []string {
		var sent []string
		for _, call := range upstream.recorded()[before:] {
			width, height := call.canvas()
			sent = append(sent, fmt.Sprintf("#%d %dx%d steps %v n %v", slices.Index(keys, strings.TrimPrefix(call.authorization, "Bearer ")), width, height, call.parameter("steps"), call.parameter("n_samples")))
		}
		return sent
	}
	diagnostic := func(run hdRun, code string) string {
		for _, diagnostic := range run.info.ConversionDiagnostics() {
			if diagnostic.Code == code {
				return diagnostic.Message
			}
		}
		return ""
	}
	kinds := func(bill *relaycommon.ProviderBill) map[string]int {
		kinds := map[string]int{}
		for _, item := range bill.Items {
			kinds[item.Kind] += item.Count
		}
		return kinds
	}
	// freeOnly plans the attempt's bill at a low estimate, as the host does
	// with the price table on, for a token that uses the free allowance only.
	freeOnly := func(info *relaycommon.RelayInfo) {
		info.Billing = &billingSession{balance: 1 << 40}
		info.PriceData.GroupRatioInfo.GroupRatio = 1
		info.PlanProviderBill(service.ProviderNovelAI, 1e-6, pricing.MinGroupRatio)
		info.TokenNovelAIAnlas = common.TokenNovelAIAnlasFreeOnly
	}
	official := func(key string, settings dto.ChannelOtherSettings) relaycommon.ChannelMeta {
		meta := officialMeta(server, key, settings)
		meta.ChannelType = constant.ChannelTypeNovelAI
		return meta
	}
	zhCN := func(c *gin.Context) { c.Request.Header.Set("Accept-Language", "zh-CN") }
	freeAllowanceOnly := common.NewMessage("Free allowance only")
	jsonHeader := http.Header{"Content-Type": {"application/json"}}
	// siteFreeOnly makes the free allowance only the site default.
	siteFreeOnly := func(t *testing.T, table string) {
		billing_setting.LoadNovelAIPricing(table)
		t.Cleanup(billing_setting.ResetNovelAIPricingForTest)
	}
	// refusedBefore is the error of a request refused before any key: a 400
	// the relay does not retry, nothing read or sent, no key held.
	refusedBefore := func(t *testing.T, run hdRun, reads, before int, keys ...string) *types.NewAPIError {
		t.Helper()
		var apiErr *types.NewAPIError
		require.ErrorAs(t, run.err, &apiErr)
		assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)
		assert.Equal(t, types.ErrorCodeInvalidRequest, apiErr.GetErrorCode())
		assert.True(t, types.IsSkipRetryError(apiErr), "no channel generates it free")
		assert.Equal(t, reads, upstream.reads(), "nothing read")
		assert.Len(t, upstream.recorded()[before:], 0, "nothing sent")
		assert.NotEmpty(t, diagnostic(run, "novelai_free_only_refused"))
		for _, key := range keys {
			assert.True(t, keyIsFree(key), key)
		}
		return apiErr
	}

	t.Run("a request outside the free limits goes as its free form, one image a call", func(t *testing.T) {
		const key = "pst-fonly-split"
		upstream.answerSubscription(t, opus(40, false, 864))
		before := len(upstream.recorded())
		run := runConverted(t, context.Background(), official(key, dto.ChannelOtherSettings{}), "/v1/images/generations",
			`{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"1536x1536","steps":40,"n":2,"seed":42}`, freeOnly)

		require.NoError(t, run.err)
		assert.Equal(t, []string{"#0 1024x1024 steps 28 n 1", "#0 1024x1024 steps 28 n 1"}, sent([]string{key}, before), "never sent as asked")
		calls := upstream.recorded()[before:]
		assert.Equal(t, []any{42.0, 43.0}, []any{calls[0].parameter("seed"), calls[1].parameter("seed")})
		_, images := run.images(t)
		assert.Len(t, images, 2)
		bill := run.info.ProviderBill
		require.True(t, bill.Settled)
		assert.Equal(t, map[string]int{"unlimited_image": 2}, kinds(bill))
		assert.InDelta(t, 2*pricing.UnlimitedImage, bill.ActualUSD().InexactFloat64(), 1e-12)
		assert.True(t, bill.ActualUSD().LessThanOrEqual(bill.ReservedAmount()))
		assert.Equal(t, true, bill.Detail["free_only"])
		assert.Equal(t, false, bill.Detail["free_fallback"])
		assert.Equal(t, 864.0, bill.Detail["account"].(map[string]any)["usage_seconds_per_percent"])
		assert.Equal(t, []*common.Message{
			freeAllowanceOnly,
			common.NewMessage("Size {{from}} → {{to}}", map[string]any{"from": "1536x1536", "to": "1024x1024"}),
			common.NewMessage("Steps {{from}} → {{to}}", map[string]any{"from": 40, "to": 28}),
			common.NewMessage("{{count}} images generated one at a time", map[string]any{"count": 2}),
		}, run.adaptor.ConsumeLogContent())
		assert.Equal(t, "free allowance only: 1536x1536 → 1024x1024, steps 40 → 28, 2 images one at a time, 2 of 2 images", diagnostic(run, "novelai_free_only"))
		_, marked := baseRefused(key)
		assert.False(t, marked)
		assert.True(t, keyIsFree(key))
	})

	t.Run("a request within the free limits goes as it is", func(t *testing.T) {
		const key = "pst-fonly-within"
		upstream.answerSubscription(t, opus(40, false, 0))
		before := len(upstream.recorded())
		run := runConverted(t, context.Background(), official(key, dto.ChannelOtherSettings{}), "/v1/images/generations",
			`{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"832x1216","steps":28}`, freeOnly)

		require.NoError(t, run.err)
		assert.Equal(t, []string{"#0 832x1216 steps 28 n 1"}, sent([]string{key}, before))
		require.True(t, run.info.ProviderBill.Settled)
		assert.Equal(t, map[string]int{"unlimited_image": 1}, kinds(run.info.ProviderBill))
		assert.Equal(t, []*common.Message{freeAllowanceOnly}, run.adaptor.ConsumeLogContent())
		assert.Equal(t, "free allowance only: no change, 1 of 1 images", diagnostic(run, "novelai_free_only"))
	})

	t.Run("a chat asking for HD gets its images one at a time, without HD", func(t *testing.T) {
		const key = "pst-fonly-chat"
		upstream.answerSubscription(t, opus(40, false, 0))
		before := len(upstream.recorded())
		run := runConverted(t, context.Background(), official(key, dto.ChannelOtherSettings{}), "/v1/chat/completions",
			`{"model":"nai-diffusion-4-5-full","size":"832x1216","n":2,"hd":true,"messages":[{"role":"user","content":"1girl"}]}`, freeOnly)

		require.NoError(t, run.err)
		require.Nil(t, run.apiErr)
		assert.Equal(t, []string{"#0 832x1216 steps 28 n 1", "#0 832x1216 steps 28 n 1"}, sent([]string{key}, before), "no enhance")
		for _, call := range upstream.recorded()[before:] {
			assert.Equal(t, generateImagePath, call.path)
		}
		var response dto.OpenAITextResponse
		require.NoError(t, common.Unmarshal(run.recorder.Body.Bytes(), &response))
		assert.Equal(t, 2, strings.Count(response.Choices[0].Message.StringContent(), "![image](data:image/png;base64,"))
		assert.Equal(t, []*common.Message{
			freeAllowanceOnly,
			common.NewMessage("{{count}} images generated one at a time", map[string]any{"count": 2}),
			common.NewMessage("HD unavailable, delivered at the standard size"),
		}, run.adaptor.ConsumeLogContent())
		assert.Equal(t, map[string]int{"unlimited_image": 2}, kinds(run.info.ProviderBill))
	})

	t.Run("HD and the upscale, which spend Anlas, are skipped", func(t *testing.T) {
		const key = "pst-fonly-hd"
		upstream.answerSubscription(t, opus(40, false, 0))
		before := len(upstream.recorded())
		run := runConverted(t, context.Background(), official(key, dto.ChannelOtherSettings{NovelAIUpscaleEnabled: true}), "/v1/images/generations",
			`{"model":"nai-diffusion-5-full","prompt":"1girl","size":"832x1216","hd":true}`, freeOnly)

		require.NoError(t, run.err)
		assert.Equal(t, []string{"#0 832x1216 steps 28 n 1"}, sent([]string{key}, before), "no enhance")
		assert.Empty(t, upstream.upscaleCalls(before))
		_, images := run.images(t)
		assert.Len(t, images, 1)
		assert.Equal(t, []*common.Message{
			freeAllowanceOnly,
			common.NewMessage("HD unavailable, delivered at the standard size"),
			upscaleNote(upscaleNotApplicable, 1),
		}, run.adaptor.ConsumeLogContent())
		assert.Equal(t, map[string]int{"v5_long_image": 1}, kinds(run.info.ProviderBill), "no HD or upscale item")
		assert.True(t, keyIsFree(key))
	})

	t.Run("keys that cannot make it free are skipped, the free one comes first", func(t *testing.T) {
		keys := keySet("pst-fonly-rank", 3)
		upstream.answerKeySubscriptions(t, map[string]string{keys[0]: scroll, keys[2]: opus(40, false, 0)})
		// The first key's and the last key's reads stand; the second was
		// never read.
		for _, key := range []string{keys[0], keys[2]} {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", nil)
			meta := official(key, dto.ChannelOtherSettings{})
			readAccount(c, &relaycommon.RelayInfo{ChannelMeta: &meta})
		}
		meta := multiKeyMeta(t, server, 964_301, 0, dto.ChannelOtherSettings{}, keys...)
		reads, before := upstream.reads(), len(upstream.recorded())
		run := runConverted(t, context.Background(), meta, "/v1/images/generations", `{"model":"nai-diffusion-5-full","prompt":"1girl","size":"1024x1024"}`, freeOnly)

		require.NoError(t, run.err)
		assert.Equal(t, []string{"#2 1024x1024 steps 28 n 1"}, sent(keys, before))
		assert.Equal(t, reads, upstream.reads(), "chosen and served from the reads that stand")
		assert.Equal(t, "key #0: skipped: the account is not an active Opus subscription; key #2: served", diagnostic(run, "novelai_key_failover"))
		assert.Equal(t, map[string]int{"v5_long_image": 1}, kinds(run.info.ProviderBill))
	})

	t.Run("NovelAI's 402 to the free form moves it to the next key, never to a paid form", func(t *testing.T) {
		keys := keySet("pst-fonly-402", 2)
		upstream.answerKeySubscriptions(t, map[string]string{keys[0]: opus(40, false, 0), keys[1]: opus(40, false, 0)})
		upstream.answerBase(t, keyAnswers(map[string]func(http.ResponseWriter, *http.Request, hdCall){keys[0]: notEnoughAnlas(30, 1)}))
		meta := multiKeyMeta(t, server, 964_302, 0, dto.ChannelOtherSettings{}, keys...)
		before := len(upstream.recorded())
		run := runConverted(t, context.Background(), meta, "/v1/images/generations", `{"model":"nai-diffusion-5-full","prompt":"1girl","size":"1024x1024"}`, freeOnly)

		require.NoError(t, run.err)
		assert.Equal(t, []string{"#0 1024x1024 steps 28 n 1", "#1 1024x1024 steps 28 n 1"}, sent(keys, before))
		refusal, marked := baseRefused(keys[0])
		require.True(t, marked)
		assert.Equal(t, 30, refusal.needed)
		assert.True(t, refusal.v5NotFree, "NovelAI charged for the allowance the read showed")
		assert.Equal(t, keys[1], run.info.ApiKey)
		assert.Equal(t, "key #0: NovelAI answered 402 (Not enough Anlas. Required: 30, Available: 1); key #1: served", diagnostic(run, "novelai_key_failover"))
		assert.Equal(t, map[string]int{"v5_long_image": 1}, kinds(run.info.ProviderBill))
		for _, key := range keys {
			assert.True(t, keyIsFree(key), key)
		}
	})

	// refusedForAMinute tells that a refusal put key behind the channel's
	// other keys (noteGenerationAnswer).
	refusedForAMinute := func(key string) bool {
		generationLinesMu.Lock()
		defer generationLinesMu.Unlock()
		_, refused := generationRefused[sha256.Sum256([]byte(key))]
		return refused
	}
	// refusesAfterFirst answers the first free call on key with images and
	// the later ones with NovelAI's 402, every call on another key with
	// images.
	refusesAfterFirst := func(key string) func(http.ResponseWriter, *http.Request, hdCall) {
		var mu sync.Mutex
		calls := 0
		return func(w http.ResponseWriter, r *http.Request, call hdCall) {
			if strings.TrimPrefix(call.authorization, "Bearer ") != key {
				hdAnswered(w, r, call)
				return
			}
			mu.Lock()
			calls++
			first := calls == 1
			mu.Unlock()
			if first {
				hdAnswered(w, r, call)
				return
			}
			notEnoughAnlas(30, 1)(w, r, call)
		}
	}

	t.Run("NovelAI's 402 part way through a split sends the rest to the next key, with their seeds", func(t *testing.T) {
		keys := keySet("pst-fonly-mid-402", 2)
		upstream.answerKeySubscriptions(t, map[string]string{keys[0]: opus(40, false, 0), keys[1]: opus(40, false, 0)})
		upstream.answerBase(t, refusesAfterFirst(keys[0]))
		meta := multiKeyMeta(t, server, 964_303, 0, dto.ChannelOtherSettings{}, keys...)
		before := len(upstream.recorded())
		run := runConverted(t, context.Background(), meta, "/v1/images/generations",
			`{"model":"nai-diffusion-5-full","prompt":"1girl","size":"1024x1024","n":2,"seed":42}`, freeOnly)

		require.NoError(t, run.err)
		require.Nil(t, run.apiErr)
		assert.Equal(t, []string{"#0 1024x1024 steps 28 n 1", "#0 1024x1024 steps 28 n 1", "#1 1024x1024 steps 28 n 1"}, sent(keys, before))
		calls := upstream.recorded()[before:]
		assert.Equal(t, []any{42.0, 43.0, 43.0}, []any{calls[0].parameter("seed"), calls[1].parameter("seed"), calls[2].parameter("seed")}, "the second image keeps its seed")
		_, images := run.images(t)
		assert.Len(t, images, 2)
		assert.Equal(t, 2, run.info.SettledImageCount())
		assert.Equal(t, map[string]int{"v5_long_image": 2}, kinds(run.info.ProviderBill))
		assert.Equal(t, []*common.Message{freeAllowanceOnly, common.NewMessage("{{count}} images generated one at a time", map[string]any{"count": 2})}, run.adaptor.ConsumeLogContent())
		refusal, marked := baseRefused(keys[0])
		require.True(t, marked, "the next V5 request skips the key")
		assert.True(t, refusal.v5NotFree)
		assert.True(t, refusedForAMinute(keys[0]))
		assert.False(t, refusedForAMinute(keys[1]))
		assert.Equal(t, keys[1], run.info.ApiKey)
		assert.Equal(t, "key #0: NovelAI answered 402 (Not enough Anlas. Required: 30, Available: 1) after 1 of 2 images; key #1: served", diagnostic(run, "novelai_key_failover"))
		for _, key := range keys {
			assert.True(t, keyIsFree(key), key)
		}
	})

	t.Run("when no other key takes the rest of a split, the images made are delivered and billed", func(t *testing.T) {
		const key = "pst-fonly-mid-402-alone"
		upstream.answerSubscription(t, opus(40, false, 0))
		upstream.answerBase(t, refusesAfterFirst(key))
		before := len(upstream.recorded())
		run := runConverted(t, context.Background(), official(key, dto.ChannelOtherSettings{}), "/v1/images/generations",
			`{"model":"nai-diffusion-5-full","prompt":"1girl","size":"1024x1024","n":2}`, freeOnly)

		require.NoError(t, run.err)
		require.Nil(t, run.apiErr)
		assert.Equal(t, []string{"#0 1024x1024 steps 28 n 1", "#0 1024x1024 steps 28 n 1"}, sent([]string{key}, before), "never a paid form")
		_, images := run.images(t)
		assert.Len(t, images, 1)
		assert.Equal(t, map[string]int{"v5_long_image": 1}, kinds(run.info.ProviderBill))
		assert.Equal(t, []*common.Message{freeAllowanceOnly, common.NewMessage("{{count}} of {{total}} images generated", map[string]any{"count": 1, "total": 2})}, run.adaptor.ConsumeLogContent())
		assert.Equal(t, "free allowance only: 2 images one at a time, 1 of 2 images; stopped: NovelAI answered 402 (Not enough Anlas. Required: 30, Available: 1)", diagnostic(run, "novelai_free_only"))
		_, marked := baseRefused(key)
		assert.True(t, marked)
		assert.True(t, refusedForAMinute(key), "the answer delivered is no key's: the refusal stands")
		assert.True(t, keyIsFree(key))
	})

	for _, tc := range []struct {
		name, language string
		periods        [2]float64
		want           string
	}{
		{"about when it is back", "zh-CN", [2]float64{864, 1800}, "V5 非 Anlas 额度已用完，约 29 分钟后恢复；可以改用 V4.5，或在令牌设置里允许使用 Anlas。"},
		{"no refill shown", "zh-CN", [2]float64{0, 0}, "V5 非 Anlas 额度已用完，暂时无法生成；可以改用 V4.5，或在令牌设置里允许使用 Anlas。"},
		{"in English", "en-US", [2]float64{864, 1800}, "The V5 free allowance is used up and should be back in about 29 min. You can use V4.5, or allow Anlas in the token settings."},
	} {
		t.Run("V5 with the allowance used up on every key: "+tc.name, func(t *testing.T) {
			disable := common.AutomaticDisableChannelEnabled
			common.AutomaticDisableChannelEnabled = true
			t.Cleanup(func() { common.AutomaticDisableChannelEnabled = disable })
			keys := keySet("pst-fonly-used-up-"+strings.ReplaceAll(tc.name, " ", "-"), 2)
			// The soonest is the first key: (2 - 0) x 864 s = 28.8 minutes.
			upstream.answerKeySubscriptions(t, map[string]string{keys[0]: opus(0, true, tc.periods[0]), keys[1]: opus(1, false, tc.periods[1])})
			meta := multiKeyMeta(t, server, 964_310+len(tc.name), 0, dto.ChannelOtherSettings{}, keys...)
			before := len(upstream.recorded())
			run := runConverted(t, context.Background(), meta, "/v1/images/generations", `{"model":"nai-diffusion-5-full","prompt":"1girl","size":"1024x1024"}`, freeOnly,
				func(c *gin.Context) { c.Request.Header.Set("Accept-Language", tc.language) })

			assert.Empty(t, upstream.recorded()[before:], "nothing generated")
			var apiErr *types.NewAPIError
			require.ErrorAs(t, run.err, &apiErr)
			assert.Equal(t, http.StatusServiceUnavailable, apiErr.StatusCode)
			assert.Equal(t, types.ErrorCodeServiceQuotaExhausted, apiErr.GetErrorCode())
			assert.False(t, types.IsSkipRetryError(apiErr), "another channel may serve it")
			assert.Equal(t, "local", service.RelayErrorSource(apiErr))
			assert.False(t, service.ShouldDisableChannel(apiErr), "never disables the channel or a key")
			assert.Equal(t, tc.want, apiErr.Error())
			assert.False(t, run.info.ProviderBill.Settled, "the host refunds a failed attempt")
			message := diagnostic(run, "novelai_free_only_refused")
			assert.Contains(t, message, "key #0: tier 3, active true, 500 Anlas, percent 0, purchasedPercent 0, isNegative true")
			assert.Contains(t, message, "key #1: tier 3, active true, 500 Anlas, percent 1, purchasedPercent 0, isNegative false")
			for _, key := range keys {
				assert.True(t, keyIsFree(key), key)
				_, marked := baseRefused(key)
				assert.False(t, marked, key)
			}
		})
	}

	t.Run("a request that needs Anlas whatever happens is refused at once", func(t *testing.T) {
		siteFreeOnly(t, `{"free_only":true}`)
		const key = "pst-fonly-precise"
		upstream.answerSubscription(t, opus(40, false, 0))
		reads, before := upstream.reads(), len(upstream.recorded())
		run := runNative(t, official(key, dto.ChannelOtherSettings{}), relayconstant.RelayModeNovelAIGenerateImage, jsonHeader,
			[]byte(`{"input":"1girl","model":"nai-diffusion-5-full","action":"generate","parameters":{"width":1024,"height":1024,"director_reference_images":["aGk="]}}`), 1, zhCN)
		apiErr := refusedBefore(t, run, reads, before, key)
		assert.Equal(t, "只用非 Anlas 额度时无法生成，这次请求要花 Anlas：精准参考。可以在令牌设置里允许使用 Anlas。", apiErr.Error())

		// On a forwarder too, whose keys are never read: a vibe past the
		// fourth costs Anlas.
		forwarder := relaycommon.ChannelMeta{ChannelBaseUrl: server.URL, ApiKey: "pst-fonly-vibes"}
		run = runNative(t, forwarder, relayconstant.RelayModeNovelAIGenerateImage, jsonHeader,
			[]byte(`{"input":"1girl","model":"nai-diffusion-4-5-full","action":"generate","parameters":{"reference_image_multiple":["dmliZQ==","dmliZQ==","dmliZQ==","dmliZQ==","dmliZQ=="]}}`), 1, zhCN)
		apiErr = refusedBefore(t, run, reads, before, forwarder.ApiKey)
		assert.Equal(t, i18n.T(run.c, i18n.MsgNovelAIFreeOnlyNeedsAnlas, map[string]any{"Reason": i18n.T(run.c, i18n.MsgNovelAIFreeOnlyReasonVibes)}), apiErr.Error())
	})

	// A key whose account is not known to make the free form free, its read
	// failed or showing no V5 allowance for a V5 model, is never sent it.
	for _, tc := range []struct {
		name, subscription, body string
	}{
		{"the account read failed", "", `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"832x1216"}`},
		{"the read shows no V5 allowance", `{"tier":3,"active":true,"trainingStepsLeft":{"fixedTrainingStepsLeft":0,"purchasedTrainingSteps":500}}`,
			`{"model":"nai-diffusion-5-full","prompt":"1girl","size":"1024x1024"}`},
	} {
		t.Run("a key not known to make it free is not sent it: "+tc.name, func(t *testing.T) {
			key := "pst-fonly-unknown-" + strings.ReplaceAll(tc.name, " ", "-")
			upstream.answerSubscription(t, tc.subscription)
			reads, before := upstream.reads(), len(upstream.recorded())
			run := runConverted(t, context.Background(), official(key, dto.ChannelOtherSettings{}), "/v1/images/generations", tc.body, freeOnly)

			var apiErr *types.NewAPIError
			require.ErrorAs(t, run.err, &apiErr)
			assert.Equal(t, http.StatusServiceUnavailable, apiErr.StatusCode)
			assert.Equal(t, types.ErrorCodeServiceQuotaExhausted, apiErr.GetErrorCode())
			assert.Equal(t, i18n.T(run.c, i18n.MsgNovelAIFreeOnlyAccounts), apiErr.Error())
			assert.Equal(t, reads+1, upstream.reads(), "read once")
			assert.Empty(t, upstream.recorded()[before:], "nothing sent")
			assert.False(t, run.info.ProviderBill.Settled)
			assert.NotEmpty(t, diagnostic(run, "novelai_free_only_refused"))
			assert.True(t, keyIsFree(key))
		})
	}

	t.Run("an edit that cannot be resized, or that the table on bills by Anlas, is refused at once", func(t *testing.T) {
		siteFreeOnly(t, `{"free_only":true}`)
		const key = "pst-fonly-edit"
		upstream.answerSubscription(t, opus(40, false, 0))
		var form bytes.Buffer
		writer := multipart.NewWriter(&form)
		part, err := writer.CreateFormFile("image", "source.png")
		require.NoError(t, err)
		_, err = part.Write(hdPNG(64, 64, hdBaseColor(0)))
		require.NoError(t, err)
		part, err = writer.CreateFormFile("request", "blob")
		require.NoError(t, err)
		_, err = part.Write([]byte(`{"input":"a fox","model":"nai-diffusion-4-5-full","action":"img2img","parameters":{"width":1536,"height":1536,"n_samples":1,"image_cache_secret_key":"pst-cache"}}`))
		require.NoError(t, err)
		require.NoError(t, writer.Close())
		reads, before := upstream.reads(), len(upstream.recorded())
		run := runNative(t, official(key, dto.ChannelOtherSettings{}), relayconstant.RelayModeNovelAIGenerateImage, http.Header{"Content-Type": {writer.FormDataContentType()}}, form.Bytes(), 1)
		apiErr := refusedBefore(t, run, reads, before, key)
		assert.Equal(t, i18n.T(run.c, i18n.MsgNovelAIFreeOnlyNeedsAnlas, map[string]any{"Reason": i18n.T(run.c, i18n.MsgNovelAIFreeOnlyReasonEdit)}), apiErr.Error())

		siteFreeOnly(t, `{"free_only":true,"edits_free_on_opus":false}`)
		edit := []byte(`{"input":"a fox","model":"nai-diffusion-4-5-full","action":"img2img","parameters":{"width":512,"height":512,"image":"aGk=","strength":0.5}}`)
		run = runNative(t, official(key, dto.ChannelOtherSettings{}), relayconstant.RelayModeNovelAIGenerateImage, jsonHeader, edit, 1, zhCN)
		apiErr = refusedBefore(t, run, reads, before, key)
		assert.Equal(t, "只用非 Anlas 额度时无法生成，这次请求要花 Anlas：图生图和局部重绘（本站按 Anlas 计费）。可以在令牌设置里允许使用 Anlas。", apiErr.Error())

		// With the table off nothing is billed by Anlas: the edit within the
		// free limits goes as it is, billed at the model's price.
		siteFreeOnly(t, `{"enabled":false,"free_only":true,"edits_free_on_opus":false}`)
		run = runNative(t, official(key, dto.ChannelOtherSettings{}), relayconstant.RelayModeNovelAIGenerateImage, jsonHeader, edit, 1, zhCN)
		require.NoError(t, run.err)
		require.Nil(t, run.apiErr)
		calls := upstream.recorded()[before:]
		require.Len(t, calls, 1)
		assert.Equal(t, ActionImg2Img, calls[0].body["action"])
		assert.Equal(t, []any{512.0, 512.0}, []any{calls[0].parameter("width"), calls[0].parameter("height")})
		assert.Nil(t, run.info.ProviderBill)
		assert.Equal(t, 1, run.info.SettledImageCount())
		assert.Equal(t, []*common.Message{freeAllowanceOnly}, run.adaptor.ConsumeLogContent())
		assert.True(t, keyIsFree(key))
	})

	t.Run("a native stream asking for several images gets the first, by the site default", func(t *testing.T) {
		siteFreeOnly(t, `{"free_only":true}`)
		const key = "pst-fonly-stream"
		upstream.answerSubscription(t, opus(40, false, 0))
		events := "event: final\ndata: {\"event_type\":\"final\",\"samp_ix\":0,\"image\":\"aGk=\"}\n\n"
		upstream.answerBase(t, func(w http.ResponseWriter, _ *http.Request, _ hdCall) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, events)
		})
		before := len(upstream.recorded())
		run := runNative(t, official(key, dto.ChannelOtherSettings{}), relayconstant.RelayModeNovelAIGenerateImageStream, jsonHeader,
			[]byte(`{"input":"1girl","model":"nai-diffusion-4-5-full","action":"generate","parameters":{"n_samples":3,"stream":"sse"}}`), 3)

		require.NoError(t, run.err)
		require.Nil(t, run.apiErr)
		calls := upstream.recorded()[before:]
		require.Len(t, calls, 1, "never sent as asked")
		assert.Equal(t, generateImageStreamPath, calls[0].path)
		assert.Equal(t, []any{1.0, "sse"}, []any{calls[0].parameter("n_samples"), calls[0].parameter("stream")})
		assert.Equal(t, events, run.recorder.Body.String())
		assert.Equal(t, 1, run.info.SettledImageCount())
		assert.Equal(t, []*common.Message{freeAllowanceOnly, common.NewMessage("{{count}} of {{total}} images generated", map[string]any{"count": 1, "total": 3})}, run.adaptor.ConsumeLogContent())
	})

	t.Run("a token's own choice beats the site default", func(t *testing.T) {
		siteFreeOnly(t, `{"free_only":true}`)
		const key = "pst-fonly-choice"
		upstream.answerSubscription(t, opus(40, false, 0))
		for _, tc := range []struct {
			choice string
			sent   string
		}{
			{common.TokenNovelAIAnlasAllow, "#0 1536x1536 steps 40 n 1"},
			{common.TokenNovelAIAnlasSite, "#0 1024x1024 steps 28 n 1"},
		} {
			before := len(upstream.recorded())
			run := runConverted(t, context.Background(), official(key, dto.ChannelOtherSettings{}), "/v1/images/generations",
				`{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"1536x1536","steps":40}`, func(info *relaycommon.RelayInfo) {
					freeOnly(info)
					info.TokenNovelAIAnlas = tc.choice
				})
			require.NoError(t, run.err, tc.choice)
			assert.Equal(t, []string{tc.sent}, sent([]string{key}, before), tc.choice)
		}
	})

	t.Run("a forwarder is never read: the free form is sent and billed at its image price", func(t *testing.T) {
		reads, before := upstream.reads(), len(upstream.recorded())
		meta := relaycommon.ChannelMeta{ChannelBaseUrl: server.URL, ApiKey: "pst-fonly-forwarder"}
		run := runConverted(t, context.Background(), meta, "/v1/images/generations",
			`{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"1536x1536","steps":40,"n":2}`, freeOnly)

		require.NoError(t, run.err)
		assert.Equal(t, []string{"#0 1024x1024 steps 28 n 1", "#0 1024x1024 steps 28 n 1"}, sent([]string{meta.ApiKey}, before))
		assert.Equal(t, reads, upstream.reads())
		require.True(t, run.info.ProviderBill.Settled)
		assert.Equal(t, map[string]int{"unlimited_image": 2}, kinds(run.info.ProviderBill))
		assert.Equal(t, true, run.info.ProviderBill.Detail["free_only"])
	})

	t.Run("with the table off the account is still read, and the images generated are billed", func(t *testing.T) {
		siteFreeOnly(t, `{"enabled":false}`)
		const key = "pst-fonly-table-off"
		upstream.answerSubscription(t, opus(40, false, 0))
		reads, before := upstream.reads(), len(upstream.recorded())
		run := runConverted(t, context.Background(), official(key, dto.ChannelOtherSettings{}), "/v1/images/generations",
			`{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"1536x1536","n":2}`, func(info *relaycommon.RelayInfo) {
				info.TokenNovelAIAnlas = common.TokenNovelAIAnlasFreeOnly
			})

		require.NoError(t, run.err)
		assert.Equal(t, []string{"#0 1024x1024 steps 28 n 1", "#0 1024x1024 steps 28 n 1"}, sent([]string{key}, before))
		assert.Equal(t, reads+1, upstream.reads(), "read to know the key makes the free form free")
		assert.Nil(t, run.info.ProviderBill)
		assert.Equal(t, 2, run.info.SettledImageCount())
	})
}

// The NovelAI price table classifies each call by the body sent and the key's
// account: an active Opus subscription's one image within the free limits
// (and, for V5, with its usage allowance left) at its class price, every
// other image at its Anlas, plus Precise References and the vibes NovelAI
// charges for. The rows are the operator's table and DEPLOY.md's worked
// examples, in yuan at the default prices.
func TestNovelAIPriceTableClassifiesCalls(t *testing.T) {
	billing_setting.ResetNovelAIPricingForTest()
	t.Cleanup(billing_setting.ResetNovelAIPricingForTest)
	pricing := billing_setting.GetNovelAIPricing()
	require.True(t, pricing.Enabled, "on by default")
	yuan := func(usd float64) float64 { return usd * operation_setting.USDExchangeRate }
	anlas := func(count int64) *int64 { return &count }
	opus := &Subscription{Tier: 3, Active: true, Anlas: anlas(500), Usage: &SubscriptionUsage{Percent: 40}}
	usedUp := &Subscription{Tier: 3, Active: true, Anlas: anlas(500), Usage: &SubscriptionUsage{Percent: 0, Negative: true}}
	lowBar := &Subscription{Tier: 3, Active: true, Anlas: anlas(500), Usage: &SubscriptionUsage{Percent: 1, PurchasedPercent: 0.5}}
	inactive := &Subscription{Tier: 3, Active: false, Anlas: anlas(500), Usage: &SubscriptionUsage{Percent: 40}}
	scroll := &Subscription{Tier: 2, Active: true, Anlas: anlas(500), Usage: &SubscriptionUsage{Percent: 40}}
	request := func(model, parameters string) string {
		return `{"input":"1girl","model":"` + model + `","action":"generate","parameters":{` + parameters + `}}`
	}
	vibe := base64.StdEncoding.EncodeToString(testImage(8, 8, solid(color.White)))
	for _, tc := range []struct {
		name    string
		body    string
		account *Subscription
		kinds   []string
		yuan    float64
	}{
		{"V4.5 within the free limits", request("nai-diffusion-4-5-full", ""), opus, []string{"unlimited_image"}, 0.02},
		{"V4 Curated", request("nai-diffusion-4-curated-preview", `"width":1024,"height":1024`), opus, []string{"unlimited_image"}, 0.02},
		{"V3 with SMEA", request("nai-diffusion-3", `"sm":true`), opus, []string{"unlimited_image"}, 0.02},
		{"V5 Medium", request("nai-diffusion-5-full-medium", `"steps":14`), opus, []string{"v5_medium_image"}, 0.06},
		{"V5 at 23 steps", request("nai-diffusion-5-full", `"steps":23`), opus, []string{"v5_image"}, 0.10},
		{"V5 Medium past 14 steps", request("nai-diffusion-5-full-medium", `"steps":20`), opus, []string{"v5_image"}, 0.10},
		{"V5 at 28 steps (the chat's random image)", request("nai-diffusion-5-full", ""), opus, []string{"v5_long_image"}, 0.12},
		{"V5 Curated at 28 steps", request("nai-diffusion-5-curated", `"steps":28`), opus, []string{"v5_long_image"}, 0.12},
		// 45 Anlas at 0.0225.
		{"V5 at 1024x1536", request("nai-diffusion-5-full", `"width":1024,"height":1536`), opus, []string{"full_price_image"}, 1.0125},
		{"V5 at 29 steps", request("nai-diffusion-5-full", `"width":1024,"height":1024,"steps":29`), opus, []string{"full_price_image"}, 32 * 0.0225},
		// 0.02 + 2 x 20 x 0.0225.
		{"three V4.5 images", request("nai-diffusion-4-5-full", `"n_samples":3`), opus, []string{"unlimited_image", "extra_image"}, 0.92},
		{"two V5 images at 28 steps", request("nai-diffusion-5-full", `"n_samples":2,"width":1024,"height":1024`), opus, []string{"v5_long_image", "extra_image"}, 0.12 + 30*0.0225},
		// The production case: 30 Anlas without the allowance.
		{"V5 with its allowance used up", request("nai-diffusion-5-full", `"width":1024,"height":1024`), usedUp, []string{"full_price_image"}, 0.675},
		{"V5 with less than 2% of the bar left", request("nai-diffusion-5-full", `"width":1024,"height":1024`), lowBar, []string{"full_price_image"}, 0.675},
		{"V4.5 with the V5 allowance used up", request("nai-diffusion-4-5-full", ""), usedUp, []string{"unlimited_image"}, 0.02},
		{"an account not read (tier unknown)", request("nai-diffusion-4-5-full", ""), nil, []string{"full_price_image"}, 20 * 0.0225},
		{"an inactive Opus subscription", request("nai-diffusion-4-5-full", ""), inactive, []string{"full_price_image"}, 20 * 0.0225},
		{"Scroll", request("nai-diffusion-4-5-full", ""), scroll, []string{"full_price_image"}, 20 * 0.0225},
		{"a model the relay does not know", request("nai-diffusion-9", `"width":1024,"height":1024`), opus, []string{"full_price_image"}, 30 * 0.0225},
		// Enhance Max is never free, and priced at the canvas it enlarges
		// to (1440x2144 for 832x1216): 45 Anlas for a V5 img2img at strength
		// 0.5 and 28 steps, as measured, 89 at full strength.
		{"Enhance Max", `{"input":"1girl","model":"nai-diffusion-5-full","action":"img2img","parameters":{"strength":0.5,"image":"aGk=","upscaled_enhance":true}}`, opus,
			[]string{"full_price_image"}, 45 * 0.0225},
		{"Enhance Max at full strength", request("nai-diffusion-5-full", `"upscaled_enhance":true`), opus, []string{"full_price_image"}, 89 * 0.0225},
		// Medium runs at 14 steps whatever is sent: fewer do not lower the
		// price of a paid image (17 Anlas at 832x1216).
		{"V5 Medium at 1 step", request("nai-diffusion-5-full-medium", `"steps":1,"n_samples":2`), opus, []string{"v5_medium_image", "extra_image"}, 0.06 + 17*0.0225},
		{"a Precise Reference", request("nai-diffusion-5-full", `"director_reference_images":["aGk="]`), opus, []string{"v5_long_image", "precise_reference"}, 0.12 + 0.12},
		{"Medium with a Precise Reference runs as High", request("nai-diffusion-5-full-medium", `"steps":14,"director_reference_images":["aGk="]`), opus, []string{"v5_image", "precise_reference"}, 0.10 + 0.12},
		{"two Precise References on two images", request("nai-diffusion-5-full", `"n_samples":2,"width":1024,"height":1024,"director_reference_images":["aGk=","aGk="]`), opus,
			[]string{"v5_long_image", "extra_image", "precise_reference"}, 0.12 + 30*0.0225 + 4*0.12},
		{"four encoded vibes are free", request("nai-diffusion-4-5-full", `"reference_image_multiple":["dmliZQ==","dmliZQ==","dmliZQ==","dmliZQ=="]`), opus, []string{"unlimited_image"}, 0.02},
		{"vibes past the fourth", request("nai-diffusion-4-5-full", `"reference_image_multiple":["dmliZQ==","dmliZQ==","dmliZQ==","dmliZQ==","dmliZQ==","dmliZQ=="]`), opus, []string{"unlimited_image", "vibe"}, 0.02 + 2*2*0.0225},
		{"a vibe NovelAI encodes", request("nai-diffusion-4-5-full", `"reference_image_multiple":["`+vibe+`"]`), opus, []string{"unlimited_image", "vibe"}, 0.02 + 2*0.0225},
		// A lenient base64 decoder skips the whitespace.
		{"a vibe NovelAI encodes after whitespace", request("nai-diffusion-4-5-full", `"reference_image_multiple":[" \t`+vibe+`","data:image/png;base64, `+vibe+`"]`), opus,
			[]string{"unlimited_image", "vibe"}, 0.02 + 2*2*0.0225},
		{"V3's vibes cost nothing", request("nai-diffusion-3", `"reference_image_multiple":["`+vibe+`","`+vibe+`","`+vibe+`","`+vibe+`","`+vibe+`"]`), opus, []string{"unlimited_image"}, 0.02},
		{"an img2img within the free limits", `{"input":"1girl","model":"nai-diffusion-4-5-full","action":"img2img","parameters":{"strength":0.5,"image":"aGk="}}`, opus, []string{"unlimited_image"}, 0.02},
		{"an img2img on an account not read is priced at its strength", `{"input":"1girl","model":"nai-diffusion-4-5-full","action":"img2img","parameters":{"strength":0.5,"image":"aGk="}}`, nil, []string{"full_price_image"}, 10 * 0.0225},
		{"keys match case-insensitively and a repeat counts its dearest", `{"input":"1girl","Model":"nai-diffusion-4-5-full","parameters":{"Width":1024,"height":1024,"width":1536,"height":1536}}`, opus, []string{"full_price_image"}, 45 * 0.0225},
	} {
		t.Run(tc.name, func(t *testing.T) {
			call := readCall([]byte(tc.body))
			items := call.items(pricing, 1, call.samples, call.billedFree(tc.account, pricing))
			var kinds []string
			for _, item := range items {
				kinds = append(kinds, item.Kind)
				if item.Note != nil {
					assert.NotContains(t, item.Note.Error(), "Anlas", "the consume log never names Anlas")
				}
			}
			assert.Equal(t, tc.kinds, kinds)
			actual := relaycommon.SumProviderBillUSD(items)
			assert.InDelta(t, tc.yuan, yuan(actual), 1e-9)
			// The worst case covers the bill on any account.
			worst := relaycommon.SumProviderBillUSD(call.worstItems(pricing))
			for _, account := range []*Subscription{opus, usedUp, nil} {
				assert.LessOrEqual(t, relaycommon.SumProviderBillUSD(call.items(pricing, 1, call.samples, call.billedFree(account, pricing))), worst+1e-12)
			}
		})
	}

	t.Run("edits priced by Anlas when the table says so", func(t *testing.T) {
		byAnlas := pricing
		byAnlas.EditsFreeOnOpus = false
		call := readCall([]byte(`{"input":"1girl","model":"nai-diffusion-4-5-full","action":"img2img","parameters":{"strength":0.5,"image":"aGk="}}`))
		assert.False(t, call.billedFree(opus, byAnlas))
		assert.InDelta(t, 10*0.0225, yuan(relaycommon.SumProviderBillUSD(call.items(byAnlas, 1, 1, false))), 1e-9)
		generate := readCall([]byte(request("nai-diffusion-4-5-full", "")))
		assert.True(t, generate.billedFree(opus, byAnlas), "a generation stays free")
	})

	t.Run("HD and the upscale", func(t *testing.T) {
		// HD on V5 832x1216 enhances at 1248x1824: 35 Anlas.
		hdWidth, hdHeight, ok := hdCanvas(832, 1216)
		require.True(t, ok)
		hd := enhanceAnlas(hdWidth*hdHeight, defaultSteps, true, false)
		assert.Equal(t, 35, hd)
		assert.InDelta(t, 0.7875, yuan(float64(hd)*pricing.Anlas), 1e-9)
		assert.InDelta(t, 0.09, yuan(pricing.Upscale), 1e-9)
	})
}

// billingSession is the request's billing session for the adaptor tests: it
// records the quota reserved and refuses past balance.
type billingSession struct {
	mu       sync.Mutex
	reserved int
	balance  int
}

func (b *billingSession) Settle(int) error    { return nil }
func (b *billingSession) Refund(*gin.Context) {}
func (b *billingSession) NeedsRefund() bool   { return true }
func (b *billingSession) GetPreConsumedQuota() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.reserved
}
func (b *billingSession) Reserve(target int) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if target > b.balance {
		return types.NewErrorWithStatusCode(errors.New("insufficient quota"), types.ErrorCodeInsufficientUserQuota, http.StatusForbidden, types.ErrOptionWithSkipRetry())
	}
	b.reserved = max(b.reserved, target)
	return nil
}
func (b *billingSession) ReserveBeforeSubmit(target int) error { return b.Reserve(target) }

// The adaptor bills what it sent and what NovelAI made: on NovelAI's own
// host it reads the key's account once a minute (tier, Anlas, the V5
// allowance), raises the reservation to the worst case of the attempt, and
// settles the images delivered at their class or their Anlas, HD and the
// upscale per image they changed. An account that cannot be read is not
// known to generate anything free. Out of Anlas, the free fallback reduces a
// request that has a free form and bills it at the class of what it made;
// one that has none fails with the relay's own message, the channel's when
// set, never NovelAI's English 402. A request a key refused is billed by the
// account of the key that served it, reserved once.
func TestNovelAIAttemptBilling(t *testing.T) {
	require.NoError(t, i18n.Init())
	resetGenerationQueue(t)
	resetFree(t)
	billing_setting.ResetNovelAIPricingForTest()
	t.Cleanup(billing_setting.ResetNovelAIPricingForTest)
	pricing := billing_setting.GetNovelAIPricing()
	yuan := func(usd float64) float64 { return usd * operation_setting.USDExchangeRate }
	upstream, server := newHDUpstream(t)
	const opusWithAllowance = `{"tier":3,"active":true,"trainingStepsLeft":{"fixedTrainingStepsLeft":0,"purchasedTrainingSteps":500},"usage":{"percent":40,"purchasedPercent":0,"isNegative":false}}`
	const allowanceUsedUp = `{"tier":3,"active":true,"trainingStepsLeft":{"fixedTrainingStepsLeft":0,"purchasedTrainingSteps":1},"usage":{"percent":0,"purchasedPercent":0,"isNegative":true}}`
	const opusWithoutAnlas = `{"tier":3,"active":true,"trainingStepsLeft":{"fixedTrainingStepsLeft":0,"purchasedTrainingSteps":0},"usage":{"percent":40,"purchasedPercent":0,"isNegative":false}}`
	type billed struct {
		run     hdRun
		bill    *relaycommon.ProviderBill
		session *billingSession
	}
	// send makes a request with a bill the host planned at its estimate.
	send := func(t *testing.T, meta relaycommon.ChannelMeta, path, body string, setup ...func(*gin.Context)) billed {
		t.Helper()
		session := &billingSession{balance: 1 << 40}
		var bill *relaycommon.ProviderBill
		run := runConverted(t, context.Background(), meta, path, body, func(info *relaycommon.RelayInfo) {
			info.Billing = session
			info.PriceData.GroupRatioInfo.GroupRatio = 1
			info.Request = nil
			// A low estimate: DoRequest raises it to the attempt's worst case.
			bill = info.PlanProviderBill(service.ProviderNovelAI, 1e-6, pricing.MinGroupRatio)
		}, setup...)
		return billed{run: run, bill: bill, session: session}
	}
	settled := func(t *testing.T, b billed) map[string]int {
		t.Helper()
		require.NoError(t, b.run.err)
		require.Nil(t, b.run.apiErr)
		require.True(t, b.bill.Settled, "the adaptor settles what it did")
		assert.True(t, b.bill.ActualUSD().LessThanOrEqual(b.bill.ReservedAmount()), "the reservation covers the bill: %s > %s", b.bill.ActualUSD(), b.bill.ReservedAmount())
		kinds := map[string]int{}
		for _, item := range b.bill.Items {
			kinds[item.Kind] += item.Count
		}
		return kinds
	}
	official := func(key string, settings dto.ChannelOtherSettings) relaycommon.ChannelMeta {
		meta := officialMeta(server, key, settings)
		meta.ChannelType = constant.ChannelTypeNovelAI
		return meta
	}

	t.Run("an Opus image within the free limits is billed at its class", func(t *testing.T) {
		upstream.answerSubscription(t, opusWithAllowance)
		upstream.answerBase(t, hdAnswered)
		reads := upstream.reads()
		b := send(t, official("pst-bill-opus", dto.ChannelOtherSettings{}), "/v1/images/generations", `{"model":"nai-diffusion-5-full","prompt":"1girl","size":"1024x1024"}`)
		assert.Equal(t, map[string]int{"v5_long_image": 1}, settled(t, b))
		assert.InDelta(t, 0.12, yuan(b.bill.ActualUSD().InexactFloat64()), 1e-9)
		assert.Equal(t, reads+1, upstream.reads())
		account := b.bill.Detail["account"].(map[string]any)
		assert.Equal(t, "available", account["v5_allowance"])
		assert.Equal(t, int64(3), account["tier"])
		assert.Equal(t, "v5_long_image", b.bill.Detail["class"])

		// The read stands for a minute.
		b = send(t, official("pst-bill-opus", dto.ChannelOtherSettings{}), "/v1/images/generations", `{"model":"nai-diffusion-5-full","prompt":"1girl","size":"1024x1024","n":2}`)
		assert.Equal(t, map[string]int{"v5_long_image": 1, "extra_image": 1}, settled(t, b))
		assert.InDelta(t, 0.12+30*0.0225, yuan(b.bill.ActualUSD().InexactFloat64()), 1e-9)
		assert.Equal(t, reads+1, upstream.reads(), "cached")
	})

	// Near the end of the V5 allowance a read stands only accountNearTTL: a
	// busy key could use the rest up within a minute while its V5 images are
	// still billed as free.
	t.Run("a read near the end of the V5 allowance is renewed sooner", func(t *testing.T) {
		near := accountNearTTL
		accountNearTTL = 0
		t.Cleanup(func() { accountNearTTL = near })
		upstream.answerSubscription(t, `{"tier":3,"active":true,"trainingStepsLeft":{"fixedTrainingStepsLeft":0,"purchasedTrainingSteps":500},"usage":{"percent":3,"purchasedPercent":1,"isNegative":false}}`)
		upstream.answerBase(t, hdAnswered)
		reads := upstream.reads()
		for range 2 {
			b := send(t, official("pst-bill-near", dto.ChannelOtherSettings{}), "/v1/images/generations", `{"model":"nai-diffusion-5-full","prompt":"1girl","size":"1024x1024"}`)
			assert.Equal(t, map[string]int{"v5_long_image": 1}, settled(t, b))
		}
		assert.Equal(t, reads+2, upstream.reads(), "read again")
	})

	t.Run("V5 without its allowance is billed by its Anlas", func(t *testing.T) {
		upstream.answerSubscription(t, `{"tier":3,"active":true,"trainingStepsLeft":{"fixedTrainingStepsLeft":0,"purchasedTrainingSteps":500},"usage":{"percent":0,"purchasedPercent":0,"isNegative":true}}`)
		upstream.answerBase(t, hdAnswered)
		b := send(t, official("pst-bill-used-up", dto.ChannelOtherSettings{}), "/v1/images/generations", `{"model":"nai-diffusion-5-full","prompt":"1girl","size":"1024x1024"}`)
		assert.Equal(t, map[string]int{"full_price_image": 1}, settled(t, b))
		assert.InDelta(t, 0.675, yuan(b.bill.ActualUSD().InexactFloat64()), 1e-9)
		assert.Equal(t, "used up", b.bill.Detail["account"].(map[string]any)["v5_allowance"])
	})

	// A 402 to a V5 image the read prices free shows NovelAI charging the
	// key's V5 images: the read records the allowance used up for the rest
	// of its time, and while the key's mark lasts a renewed read is taken
	// so as well, so a V5 image NovelAI then serves on the key is billed by
	// its Anlas, as the relay priced it.
	t.Run("V5 images NovelAI charges although the read shows the allowance are billed by their Anlas", func(t *testing.T) {
		const key = "pst-bill-v5-charged"
		upstream.answerSubscription(t, `{"tier":3,"active":true,"trainingStepsLeft":{"fixedTrainingStepsLeft":0,"purchasedTrainingSteps":20},"usage":{"percent":40,"purchasedPercent":0,"isNegative":false}}`)
		upstream.answerBase(t, notEnoughAnlas(30, 20))
		const small = `{"model":"nai-diffusion-5-full","prompt":"1girl","size":"512x512"}`
		b := send(t, official(key, dto.ChannelOtherSettings{}), "/v1/images/generations", `{"model":"nai-diffusion-5-full","prompt":"1girl","size":"1024x1024"}`)
		require.Error(t, b.run.err)
		refusal, marked := baseRefused(key)
		require.True(t, marked)
		require.True(t, refusal.v5NotFree)

		upstream.answerBase(t, hdAnswered)
		for _, round := range []string{"marked", "the mark lifted by the paid answer"} {
			b = send(t, official(key, dto.ChannelOtherSettings{}), "/v1/images/generations", small)
			assert.Equal(t, map[string]int{"full_price_image": 1}, settled(t, b), round)
			assert.Equal(t, "used up", b.bill.Detail["account"].(map[string]any)["v5_allowance"], round)
			assert.InDelta(t, 8*0.0225, yuan(b.bill.ActualUSD().InexactFloat64()), 1e-9, round)
		}
		_, marked = baseRefused(key)
		assert.False(t, marked)

		// A read renewed while a mark lasts.
		accounts.Clear()
		noteBaseRefusal(key, 30, true)
		reads := upstream.reads()
		b = send(t, official(key, dto.ChannelOtherSettings{}), "/v1/images/generations", small)
		assert.Equal(t, reads+1, upstream.reads(), "read again")
		assert.Equal(t, map[string]int{"full_price_image": 1}, settled(t, b))
	})

	t.Run("an account that cannot be read is priced by its Anlas", func(t *testing.T) {
		upstream.answerSubscription(t, "")
		upstream.answerBase(t, hdAnswered)
		b := send(t, official("pst-bill-unread", dto.ChannelOtherSettings{}), "/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"832x1216"}`)
		assert.Equal(t, map[string]int{"full_price_image": 1}, settled(t, b))
		assert.InDelta(t, 20*0.0225, yuan(b.bill.ActualUSD().InexactFloat64()), 1e-9)
		assert.Equal(t, false, b.bill.Detail["account"].(map[string]any)["read"])
	})

	t.Run("a forwarder is never read: tier unknown", func(t *testing.T) {
		upstream.answerSubscription(t, opusWithAllowance)
		upstream.answerBase(t, hdAnswered)
		reads := upstream.reads()
		meta := relaycommon.ChannelMeta{ChannelBaseUrl: server.URL, ApiKey: "pst-bill-forwarder", ChannelType: constant.ChannelTypeNovelAI}
		b := send(t, meta, "/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"832x1216"}`)
		assert.Equal(t, map[string]int{"full_price_image": 1}, settled(t, b))
		assert.Equal(t, reads, upstream.reads())
		assert.Equal(t, "not NovelAI's own host", b.bill.Detail["account"].(map[string]any)["reason"])
	})

	t.Run("HD only when asked, billed per image enhanced", func(t *testing.T) {
		upstream.answerSubscription(t, opusWithAllowance)
		upstream.answerBase(t, hdAnswered)
		plain := send(t, official("pst-bill-hd", dto.ChannelOtherSettings{}), "/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"512x512"}`)
		assert.Equal(t, map[string]int{"unlimited_image": 1}, settled(t, plain))
		hd := send(t, official("pst-bill-hd", dto.ChannelOtherSettings{}), "/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"512x512","n":2,"hd":true}`)
		kinds := settled(t, hd)
		assert.Equal(t, map[string]int{"unlimited_image": 1, "extra_image": 1, "hd": 2}, kinds)
		assert.Greater(t, hd.bill.ReservedUSD, plain.bill.ReservedUSD, "the reservation covers HD on every image")
		var hdItem relaycommon.ProviderBillItem
		for _, item := range hd.bill.Items {
			if item.Kind == billing_setting.NovelAIItemHD {
				hdItem = item
			}
		}
		assert.Equal(t, hd.run.adaptor.passes.hdAnlas, hdItem.Anlas)
		assert.InDelta(t, float64(hdItem.Anlas)*pricing.Anlas, hdItem.UnitUSD, 1e-12)
	})

	t.Run("an HD pass NovelAI refuses adds nothing", func(t *testing.T) {
		upstream.answerSubscription(t, opusWithAllowance)
		upstream.answerBase(t, hdAnswered)
		upstream.enhance(hdAnswer(http.StatusInternalServerError, "application/json", []byte(`{"statusCode":500,"message":"busy"}`)))
		b := send(t, official("pst-bill-hd-failed", dto.ChannelOtherSettings{}), "/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"512x512","hd":true}`)
		assert.Equal(t, map[string]int{"unlimited_image": 1}, settled(t, b))
	})

	t.Run("an upscale is billed per image upscaled", func(t *testing.T) {
		upstream.answerSubscription(t, opusWithAllowance)
		upstream.answerBase(t, hdAnswered)
		b := send(t, official("pst-bill-upscale", dto.ChannelOtherSettings{NovelAIUpscaleEnabled: true}), "/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"512x512","n":2}`)
		assert.Equal(t, map[string]int{"unlimited_image": 1, "extra_image": 1, "upscale": 2}, settled(t, b))
	})

	t.Run("the fallback's reduced images are billed at their class", func(t *testing.T) {
		upstream.answerSubscription(t, opusWithoutAnlas)
		upstream.answerBase(t, upstream.opusWithoutAnlas)
		free := dto.ChannelOtherSettings{NovelAIFreeFallback: true}
		before := len(upstream.recorded())
		b := send(t, official("pst-bill-reduced", free), "/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"1536x1536","n":2,"steps":40}`)
		calls := upstream.recorded()[before:]
		require.Len(t, calls, 2, "known out of Anlas: straight to the free form, one call an image")
		for _, call := range calls {
			assert.Equal(t, [5]any{"/ai/generate-image", "1024x1024", 28.0, 1.0, call.parameter("seed")}, freeShape(call))
		}
		assert.Equal(t, map[string]int{"unlimited_image": 2}, settled(t, b))
		assert.InDelta(t, 0.04, yuan(b.bill.ActualUSD().InexactFloat64()), 1e-9)
		assert.Equal(t, true, b.bill.Detail["free_fallback"])
	})

	t.Run("the production case: V5 without its allowance or Anlas", func(t *testing.T) {
		refusal := hdAnswer(http.StatusPaymentRequired, "application/json", []byte(`{"statusCode":402,"message":"Not enough Anlas. Required: 30, Available: 1"}`))
		zhCN := func(c *gin.Context) { c.Request.Header.Set("Accept-Language", "zh-CN") }
		for _, tc := range []struct {
			name     string
			settings dto.ChannelOtherSettings
			want     string
		}{
			{"the fallback off", dto.ChannelOtherSettings{}, "NovelAI 账号的 Anlas 已用完，V5 非 Anlas 额度也已用完，暂时无法生成，请改用 V4.5 或更早的模型，或稍后再试。"},
			{"the fallback on", dto.ChannelOtherSettings{NovelAIFreeFallback: true}, "NovelAI 账号的 Anlas 已用完，V5 非 Anlas 额度也已用完，暂时无法生成，请改用 V4.5 或更早的模型，或稍后再试。"},
			{"the channel's own message", dto.ChannelOtherSettings{NovelAIFreeFallback: true, NovelAINoAnlasMessage: "  绘图额度暂时用完了，请联系客服。 "}, "绘图额度暂时用完了，请联系客服。"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				upstream.answerSubscription(t, allowanceUsedUp)
				upstream.answerBase(t, refusal)
				before := len(upstream.recorded())
				key := "pst-bill-production-" + strconv.Itoa(len(tc.name))
				b := send(t, official(key, tc.settings), "/v1/images/generations", `{"model":"nai-diffusion-5-full","prompt":"1girl","size":"1024x1024"}`, zhCN)
				assert.Len(t, upstream.recorded()[before:], 1, "sent once: nothing to reduce")
				var apiErr *types.NewAPIError
				require.ErrorAs(t, b.run.err, &apiErr)
				assert.Equal(t, tc.want, apiErr.Error())
				assert.Equal(t, http.StatusServiceUnavailable, apiErr.StatusCode)
				assert.Equal(t, types.ErrorCodeServiceQuotaExhausted, apiErr.GetErrorCode())
				assert.False(t, types.IsSkipRetryError(apiErr), "another channel may serve it")
				assert.Equal(t, "stop", service.DecideRelayRetry(b.run.c, apiErr, 0).Action, "no attempt left")
				assert.NotContains(t, apiErr.ToOpenAIError().Message, "Required")
				assert.False(t, b.bill.Settled, "a failed attempt is refunded by the host")
				diagnostics := b.run.info.ConversionDiagnostics()
				require.NotEmpty(t, diagnostics)
				message := diagnostics[len(diagnostics)-1].Message
				assert.Contains(t, message, "Not enough Anlas. Required: 30, Available: 1", "NovelAI's text for the admins")
				assert.Contains(t, message, "the account had 1 Anlas when read")
				if tc.settings.NovelAIFreeFallback {
					assert.Contains(t, message, "the V5 free allowance is used up")
				}
			})
		}
	})

	// The observed case: the chat's 「随机图片」, V5 at 1024x1024 and 28 steps,
	// on an Opus account whose read shows its V5 allowance and no Anlas, while
	// NovelAI charges 30 Anlas for it. The 402 moves the request, unchanged,
	// to the channel's next key, billed by that key's account; the refusing
	// key is marked for V5 images too, so the next such request skips it. On a
	// single key it fails with the V5 message.
	const randomImage = `{"model":"nai-diffusion-5-full","messages":[{"role":"user","content":"随机图片"}]}`
	t.Run("the observed case: another key serves the chat's random image", func(t *testing.T) {
		keys := []string{"pst-bill-random-0", "pst-bill-random-1"}
		upstream.answerKeySubscriptions(t, map[string]string{keys[0]: opusWithoutAnlas, keys[1]: opusWithAllowance, "pst-bill-random-alone": opusWithAllowance})
		upstream.answerBase(t, keyAnswers(map[string]func(http.ResponseWriter, *http.Request, hdCall){keys[0]: notEnoughAnlas(30, 0)}))
		meta := multiKeyMeta(t, server, 964_150, 0, dto.ChannelOtherSettings{}, keys...)
		before := len(upstream.recorded())
		b := send(t, meta, "/v1/chat/completions", randomImage)
		assert.Equal(t, map[string]int{"v5_long_image": 1}, settled(t, b))
		assert.InDelta(t, 0.12, yuan(b.bill.ActualUSD().InexactFloat64()), 1e-9)
		var sent []string
		for _, call := range upstream.recorded()[before:] {
			width, height := call.canvas()
			sent = append(sent, fmt.Sprintf("%s %dx%d steps %v", call.authorization, width, height, call.parameter("steps")))
		}
		assert.Equal(t, []string{"Bearer " + keys[0] + " 1024x1024 steps 28", "Bearer " + keys[1] + " 1024x1024 steps 28"}, sent)
		assert.Equal(t, keys[1], b.run.info.ApiKey)
		account := b.bill.Detail["account"].(map[string]any)
		assert.Equal(t, int64(500), account["anlas"], "the serving key's account")
		assert.Equal(t, "available", account["v5_allowance"])
		refusal, marked := baseRefused(keys[0])
		require.True(t, marked)
		assert.Equal(t, 30, refusal.needed)
		assert.True(t, refusal.v5NotFree, "NovelAI charged for the allowance the read showed")
		alone := send(t, official("pst-bill-random-alone", dto.ChannelOtherSettings{}), "/v1/chat/completions", randomImage)
		settled(t, alone)
		assert.Equal(t, alone.bill.ReservedUSD, b.bill.ReservedUSD, "reserved once, at the single key's worst case")

		before = len(upstream.recorded())
		b = send(t, meta, "/v1/chat/completions", randomImage)
		assert.Equal(t, map[string]int{"v5_long_image": 1}, settled(t, b))
		require.Len(t, upstream.recorded()[before:], 1)
		assert.Equal(t, "Bearer "+keys[1], upstream.recorded()[before].authorization, "the refusing key is skipped")
		diagnostics := b.run.info.ConversionDiagnostics()
		require.NotEmpty(t, diagnostics)
		assert.Equal(t, fmt.Sprintf("key #0: skipped: the key was out of Anlas until %s (NovelAI refused about 30 Anlas); key #1: served", refusal.until.Format(time.TimeOnly)), diagnostics[0].Message)
	})

	t.Run("the observed case on a single key fails with the V5 message", func(t *testing.T) {
		zhCN := func(c *gin.Context) { c.Request.Header.Set("Accept-Language", "zh-CN") }
		for _, settings := range []dto.ChannelOtherSettings{{}, {NovelAIFreeFallback: true}} {
			key := "pst-bill-random-single-" + strconv.FormatBool(settings.NovelAIFreeFallback)
			upstream.answerKeySubscriptions(t, map[string]string{key: opusWithoutAnlas})
			upstream.answerBase(t, notEnoughAnlas(30, 0))
			before := len(upstream.recorded())
			b := send(t, official(key, settings), "/v1/chat/completions", randomImage, zhCN)
			assert.Len(t, upstream.recorded()[before:], 1, "sent once")
			var apiErr *types.NewAPIError
			require.ErrorAs(t, b.run.err, &apiErr)
			assert.Equal(t, "NovelAI 账号的 Anlas 已用完，V5 非 Anlas 额度也已用完，暂时无法生成，请改用 V4.5 或更早的模型，或稍后再试。", apiErr.Error())
			assert.Equal(t, http.StatusServiceUnavailable, apiErr.StatusCode)
			assert.False(t, b.bill.Settled, "a failed attempt is refunded by the host")
			diagnostics := b.run.info.ConversionDiagnostics()
			require.NotEmpty(t, diagnostics)
			message := diagnostics[len(diagnostics)-1].Message
			assert.Contains(t, message, "Not enough Anlas. Required: 30, Available: 0")
			assert.Contains(t, message, "the request costs the account about 0 Anlas")
			assert.Contains(t, message, "its V5 allowance read percent 40, purchasedPercent 0, isNegative false")
			if settings.NovelAIFreeFallback {
				assert.Contains(t, message, "NovelAI refused a free V5 image on the key")
			}
		}
	})

	t.Run("an English client gets the English message", func(t *testing.T) {
		upstream.answerSubscription(t, allowanceUsedUp)
		upstream.answerBase(t, hdAnswer(http.StatusPaymentRequired, "application/json", []byte(`{"statusCode":402,"message":"Not enough Anlas. Required: 30, Available: 1"}`)))
		b := send(t, official("pst-bill-production-en", dto.ChannelOtherSettings{}), "/v1/images/generations", `{"model":"nai-diffusion-5-full","prompt":"1girl","size":"1024x1024"}`,
			func(c *gin.Context) { c.Request.Header.Set("Accept-Language", "en-US") })
		var apiErr *types.NewAPIError
		require.ErrorAs(t, b.run.err, &apiErr)
		assert.Equal(t, i18n.T(b.run.c, i18n.MsgNovelAINoAnlasV5), apiErr.Error())
		assert.True(t, strings.HasPrefix(apiErr.Error(), "The NovelAI account is out of Anlas"))
	})

	t.Run("Precise Reference out of Anlas fails with the general message", func(t *testing.T) {
		upstream.answerSubscription(t, opusWithoutAnlas)
		upstream.answerBase(t, upstream.refuseAll)
		before := len(upstream.recorded())
		b := send(t, official("pst-bill-precise", dto.ChannelOtherSettings{NovelAIFreeFallback: true}), "/v1/images/generations",
			`{"model":"nai-diffusion-5-full","prompt":"1girl","size":"1024x1024","parameters":{"director_reference_images":["aGk="],"director_reference_descriptions":[{"caption":{"base_caption":"character","char_captions":[]},"legacy_uc":false}],"director_reference_information_extracted":[1],"director_reference_strength_values":[1],"director_reference_secondary_strength_values":[0]}}`)
		assert.Len(t, upstream.recorded()[before:], 1, "sent as asked: the relay never drops references")
		var apiErr *types.NewAPIError
		require.ErrorAs(t, b.run.err, &apiErr)
		assert.Equal(t, i18n.T(b.run.c, i18n.MsgNovelAINoAnlas), apiErr.Error())
		assert.Contains(t, b.run.info.ConversionDiagnostics()[len(b.run.info.ConversionDiagnostics())-1].Message, "Precise Reference")
	})

	t.Run("the reservation needs balance for the worst case", func(t *testing.T) {
		upstream.answerSubscription(t, opusWithAllowance)
		upstream.answerBase(t, hdAnswered)
		before := len(upstream.recorded())
		session := &billingSession{balance: 1}
		run := runConverted(t, context.Background(), official("pst-bill-poor", dto.ChannelOtherSettings{}), "/v1/images/generations",
			`{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"1536x1536"}`, func(info *relaycommon.RelayInfo) {
				info.Billing = session
				info.PriceData.GroupRatioInfo.GroupRatio = 1
				info.PlanProviderBill(service.ProviderNovelAI, 1e-9, pricing.MinGroupRatio)
			})
		var apiErr *types.NewAPIError
		require.ErrorAs(t, run.err, &apiErr)
		assert.Equal(t, types.ErrorCodeInsufficientUserQuota, apiErr.GetErrorCode())
		assert.Empty(t, upstream.recorded()[before:], "nothing sent")
		assert.True(t, keyIsFree("pst-bill-poor"))
	})

	// The free allowance only reserves the free form at its image price, so a
	// balance that covers it is enough; the same request allowed to spend
	// Anlas needs its worst case.
	t.Run("free-only needs balance only for the free form", func(t *testing.T) {
		upstream.answerSubscription(t, opusWithAllowance)
		upstream.answerBase(t, hdAnswered)
		usd := relaycommon.SumProviderBillUSD([]relaycommon.ProviderBillItem{billing_setting.NovelAIBillItem(billing_setting.NovelAIItemV5LongImage, 2, pricing.V5LongImage, 0)})
		quota, err := common.QuotaFromDecimalStrict(decimal.NewFromFloat(usd).Mul(decimal.NewFromFloat(common.QuotaPerUnit)))
		require.NoError(t, err)
		for _, choice := range []string{common.TokenNovelAIAnlasFreeOnly, common.TokenNovelAIAnlasAllow} {
			before := len(upstream.recorded())
			session := &billingSession{balance: quota}
			run := runConverted(t, context.Background(), official("pst-bill-free-only-"+choice, dto.ChannelOtherSettings{}), "/v1/images/generations",
				`{"model":"nai-diffusion-5-full","prompt":"1girl","size":"1536x1536","n":2}`, func(info *relaycommon.RelayInfo) {
					info.Billing = session
					info.PriceData.GroupRatioInfo.GroupRatio = 1
					info.PlanProviderBill(service.ProviderNovelAI, 1e-9, pricing.MinGroupRatio)
					info.TokenNovelAIAnlas = choice
				})
			if choice == common.TokenNovelAIAnlasAllow {
				var apiErr *types.NewAPIError
				require.ErrorAs(t, run.err, &apiErr)
				assert.Equal(t, types.ErrorCodeInsufficientUserQuota, apiErr.GetErrorCode())
				assert.Empty(t, upstream.recorded()[before:], "nothing sent")
				continue
			}
			require.NoError(t, run.err)
			assert.Len(t, upstream.recorded()[before:], 2)
			assert.Equal(t, quota, session.reserved)
			require.True(t, run.info.ProviderBill.Settled)
			assert.InDelta(t, 2*pricing.V5LongImage, run.info.ProviderBill.ActualUSD().InexactFloat64(), 1e-12)
		}
	})

	// Before a channel is chosen, and on a NovelAI channel, the estimate of a
	// request that uses the free allowance only is each image at its model's
	// dearest image price, without HD or the upscale; on a channel of another
	// type (which refuses it) it is the request as asked.
	t.Run("the estimate is the free form at the family's dearest image price", func(t *testing.T) {
		estimate := func(meta *relaycommon.ChannelMeta, choice string) float64 {
			t.Helper()
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"nai-diffusion-5-full","prompt":"1girl","size":"1536x1536","n":2,"hd":true}`))
			c.Request.Header.Set("Content-Type", "application/json")
			request := &dto.ImageRequest{}
			require.NoError(t, common.UnmarshalBodyReusable(c, request))
			info := &relaycommon.RelayInfo{ChannelMeta: meta, Request: request, RelayMode: relayconstant.RelayModeImagesGenerations, OriginModelName: request.Model, TokenNovelAIAnlas: choice}
			if meta != nil {
				info.UpstreamModelName = request.Model
			}
			usd, ok := estimateBill(c, info, 0)
			require.True(t, ok)
			return usd
		}
		novelAI := &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeNovelAI, ChannelOtherSettings: dto.ChannelOtherSettings{NovelAIUpscaleEnabled: true}}
		openAI := &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeOpenAI}
		assert.InDelta(t, 2*pricing.V5LongImage, estimate(nil, common.TokenNovelAIAnlasFreeOnly), 1e-12, "before a channel is chosen")
		assert.InDelta(t, 2*pricing.V5LongImage, estimate(novelAI, common.TokenNovelAIAnlasFreeOnly), 1e-12)
		assert.Greater(t, estimate(novelAI, common.TokenNovelAIAnlasAllow), 2*pricing.V5LongImage)
		assert.Equal(t, estimate(openAI, common.TokenNovelAIAnlasAllow), estimate(openAI, common.TokenNovelAIAnlasFreeOnly))
	})

	t.Run("without a bill nothing is read or settled", func(t *testing.T) {
		upstream.answerSubscription(t, opusWithAllowance)
		upstream.answerBase(t, hdAnswered)
		reads := upstream.reads()
		run := runConverted(t, context.Background(), official("pst-bill-none", dto.ChannelOtherSettings{}), "/v1/images/generations",
			`{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"512x512"}`, nil)
		require.NoError(t, run.err)
		assert.Nil(t, run.info.ProviderBill)
		assert.Equal(t, reads, upstream.reads(), "no account read for a request the table does not price")
	})
}

// The relay hands the reading of each key it reads anyway to the console, by
// the key's index in the channel: the account as the relay prices it, at the
// time it was fetched. A node writes a channel's readings at once when a
// key's state changes, otherwise at most every readingPersistInterval. A 402
// showing the V5 allowance used up is handed at once, with the reading when
// one stands and as a mark otherwise. A forwarder is never read, so nothing
// is handed for it.
func TestRelayHandsTheKeysReadingToTheConsole(t *testing.T) {
	require.NoError(t, i18n.Init())
	resetGenerationQueue(t)
	resetFree(t)
	upstream, server := newHDUpstream(t)
	upstream.answerBase(t, hdAnswered)
	type handed struct {
		channel int
		updates []model.NovelAIReadingUpdate
	}
	var mu sync.Mutex
	var got []handed
	savedRecord, savedInterval := recordReadings, readingPersistInterval
	recordReadings = func(channelID int, updates []model.NovelAIReadingUpdate) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, handed{channel: channelID, updates: updates})
	}
	t.Cleanup(func() {
		recordReadings, readingPersistInterval = savedRecord, savedInterval
		clear(readingsByChannel)
	})
	clear(readingsByChannel)
	take := func() []handed {
		mu.Lock()
		defer mu.Unlock()
		taken := got
		got = nil
		return taken
	}
	settings := dto.ChannelOtherSettings{NovelAIFreeFallback: true, NovelAIHDDisabled: true}
	const v45 = `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"1024x1024","hd":false}`
	const usedUp = `{"tier":3,"active":true,"trainingStepsLeft":{"fixedTrainingStepsLeft":0,"purchasedTrainingSteps":12},"usage":{"percent":0,"purchasedPercent":0,"isNegative":true,"timeUntilNextPercent":7888}}`
	keys := []string{"pst-test-hand-0", "pst-test-hand-1"}
	upstream.answerKeySubscriptions(t, map[string]string{keys[0]: ownerSubscription, keys[1]: usedUp})
	meta := multiKeyMeta(t, server, 964_501, 1, settings, keys...)

	before := time.Now().Unix()
	run := runHD(t, context.Background(), meta, "/v1/images/generations", v45)
	require.NoError(t, run.err)
	first := take()
	require.Len(t, first, 1, "a key's first reading is written at once")
	assert.Equal(t, 964_501, first[0].channel)
	require.Len(t, first[0].updates, 1)
	update := first[0].updates[0]
	assert.Equal(t, 1, update.Index)
	assert.Equal(t, keys[1], update.Key)
	assert.False(t, update.Refused)
	assert.Equal(t, model.NovelAIV5UsedUp, model.NovelAIV5State(&update.Reading))
	assert.Equal(t, model.NovelAIReadingByRelay, update.Reading.Source)
	assert.GreaterOrEqual(t, update.Reading.ReadAt, before)
	assert.LessOrEqual(t, update.Reading.ReadAt, time.Now().Unix())
	assert.Equal(t, update.Reading.ReadAt+2*7888, update.Reading.RecoverAt)

	// The read stands: nothing new. A new read in the same state waits for
	// the interval, and the background flush writes it.
	run = runHD(t, context.Background(), meta, "/v1/images/generations", v45)
	require.NoError(t, run.err)
	assert.Empty(t, take())
	accounts.Clear()
	run = runHD(t, context.Background(), meta, "/v1/images/generations", v45)
	require.NoError(t, run.err)
	assert.Empty(t, take(), "same state within the interval")
	flushStaleReadings(time.Now())
	assert.Empty(t, take())
	flushStaleReadings(time.Now().Add(readingPersistInterval))
	flushed := take()
	require.Len(t, flushed, 1)
	require.Len(t, flushed[0].updates, 1)
	assert.Equal(t, 1, flushed[0].updates[0].Index)
	assert.Equal(t, model.NovelAIV5UsedUp, model.NovelAIV5State(&flushed[0].updates[0].Reading))

	// A 402 for a V5 image the standing read prices free: the read marked
	// used up is handed at once.
	const charged = "pst-test-hand-charged"
	upstream.answerSubscription(t, `{"tier":3,"active":true,"trainingStepsLeft":{"fixedTrainingStepsLeft":0,"purchasedTrainingSteps":20},"usage":{"percent":40,"purchasedPercent":0,"isNegative":false}}`)
	upstream.answerBase(t, notEnoughAnlas(30, 20))
	single := officialMeta(server, charged, settings)
	single.ChannelId = 964_502
	run = runHD(t, context.Background(), single, "/v1/images/generations", `{"model":"nai-diffusion-5-full","prompt":"1girl","size":"1024x1024","hd":false}`)
	require.Error(t, run.err)
	refusal, marked := baseRefused(charged)
	require.True(t, marked)
	require.True(t, refusal.v5NotFree)
	refused := take()
	require.Len(t, refused, 2, "the reading, then the 402")
	last := refused[1].updates[0]
	assert.Equal(t, 0, last.Index)
	assert.Equal(t, charged, last.Key)
	assert.Equal(t, model.NovelAIReadingByRefusal, last.Reading.Source)
	assert.NotZero(t, last.Reading.RefusedAt)
	require.NotNil(t, last.Reading.Usage)
	assert.True(t, last.Reading.Usage.Negative)
	assert.Equal(t, 40.0, last.Reading.Usage.Percent)
	assert.Equal(t, int64(20), *last.Reading.Anlas)
	assert.Equal(t, model.NovelAIV5UsedUp, model.NovelAIV5State(&last.Reading))

	// The read no longer stands when the 402 comes: only the mark.
	savedTTL := accountTTL
	accountTTL = 0
	t.Cleanup(func() { accountTTL = savedTTL })
	baseCannotPay.Clear()
	const expired = "pst-test-hand-expired"
	single.ApiKey, single.ChannelId = expired, 964_503
	run = runHD(t, context.Background(), single, "/v1/images/generations", `{"model":"nai-diffusion-5-full","prompt":"1girl","size":"1024x1024","hd":false}`)
	require.Error(t, run.err)
	marks := take()
	require.Len(t, marks, 2)
	assert.Equal(t, []model.NovelAIReadingUpdate{{Index: 0, Key: expired, Refused: true}}, marks[1].updates)
	accountTTL = savedTTL

	// A forwarder is never read.
	forwarder := relaycommon.ChannelMeta{ChannelBaseUrl: server.URL, ApiKey: "pst-test-hand-forwarder", ChannelId: 964_504, ChannelOtherSettings: settings}
	upstream.answerBase(t, hdAnswered)
	run = runHD(t, context.Background(), forwarder, "/v1/images/generations", v45)
	require.NoError(t, run.err)
	assert.Empty(t, take())
}
