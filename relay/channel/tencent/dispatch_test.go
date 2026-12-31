package tencent

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/relay/channel/openai"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDispatchAdaptorInit(t *testing.T) {
	tests := []struct {
		name        string
		apiKey      string
		baseURL     string
		wantTC3     bool
		wantBaseURL string
	}{
		{
			name:        "legacy three-segment key selects TC3 adaptor and keeps base url",
			apiKey:      "1300000000|AKIDxxxxxxxx|secretxxxxxxxx",
			baseURL:     constant.ChannelBaseURLs[constant.ChannelTypeTencent],
			wantTC3:     true,
			wantBaseURL: constant.ChannelBaseURLs[constant.ChannelTypeTencent],
		},
		{
			name:        "tokenhub key with default base url rewrites to tokenhub",
			apiKey:      "sk-xxxxxxxxxxxxxxxx",
			baseURL:     constant.ChannelBaseURLs[constant.ChannelTypeTencent],
			wantTC3:     false,
			wantBaseURL: tokenHubBaseURL,
		},
		{
			name:        "tokenhub key with empty base url rewrites to tokenhub",
			apiKey:      "sk-xxxxxxxxxxxxxxxx",
			baseURL:     "",
			wantTC3:     false,
			wantBaseURL: tokenHubBaseURL,
		},
		{
			name:        "tokenhub key with custom base url is preserved",
			apiKey:      "sk-xxxxxxxxxxxxxxxx",
			baseURL:     "https://proxy.example.com",
			wantTC3:     false,
			wantBaseURL: "https://proxy.example.com",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{
				ChannelType:    constant.ChannelTypeTencent,
				ApiKey:         tt.apiKey,
				ChannelBaseUrl: tt.baseURL,
			}}

			dispatch := &DispatchAdaptor{}
			dispatch.Init(info)

			require.NotNil(t, dispatch.Adaptor)
			if tt.wantTC3 {
				assert.IsType(t, &Adaptor{}, dispatch.Adaptor)
			} else {
				assert.IsType(t, &openai.Adaptor{}, dispatch.Adaptor)
			}
			assert.Equal(t, tt.wantBaseURL, info.ChannelBaseUrl)
		})
	}
}

// Tencent recomputes the TC3 signature from the request it receives, so the
// signature must cover what param overrides and request plugins changed.
func TestTC3SignatureCoversTheSentRequest(t *testing.T) {
	gin.SetMode(gin.TestMode)
	service.InitHttpClient()
	var received *http.Request
	var receivedBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received = r
		receivedBody, _ = io.ReadAll(r.Body)
	}))
	defer server.Close()

	const apiKey = "1300000000|AKIDexample|secretexample"
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	c.Request.Header.Set("Content-Type", "application/json; charset=utf-8")
	common.SetContextKey(c, constant.ContextKeyChannelKey, apiKey)
	info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{
		ChannelType: constant.ChannelTypeTencent, ApiKey: apiKey, ChannelBaseUrl: server.URL,
	}}
	adaptor := &DispatchAdaptor{}
	adaptor.Init(info)
	converted, err := adaptor.ConvertOpenAIRequest(c, info, &dto.GeneralOpenAIRequest{
		Model: "hunyuan-pro", Messages: []dto.Message{{Role: "user", Content: "1 < 2 & 3"}},
	})
	require.NoError(t, err)
	body, err := common.Marshal(converted)
	require.NoError(t, err)
	overridden := strings.Replace(string(body), "{", `{"TopP":0.5,`, 1)
	outbound, closer, err := relaycommon.NewOutboundJSONBody([]byte(overridden))
	require.NoError(t, err)
	defer closer.Close()

	_, err = adaptor.DoRequest(c, info, outbound)
	require.NoError(t, err)
	require.NotNil(t, received)
	assert.Equal(t, overridden, string(receivedBody))

	seconds, err := strconv.ParseInt(received.Header.Get("X-TC-Timestamp"), 10, 64)
	require.NoError(t, err)
	date := time.Unix(seconds, 0).UTC().Format("2006-01-02")
	canonicalRequest := "POST\n/\n\ncontent-type:" + received.Header.Get("Content-Type") +
		"\nhost:hunyuan.tencentcloudapi.com\nx-tc-action:chatcompletions\n\ncontent-type;host;x-tc-action\n" + sha256hex(string(receivedBody))
	stringToSign := "TC3-HMAC-SHA256\n" + received.Header.Get("X-TC-Timestamp") + "\n" + date + "/hunyuan/tc3_request\n" + sha256hex(canonicalRequest)
	key := hmacSha256("tc3_request", hmacSha256("hunyuan", hmacSha256(date, "TC3secretexample")))
	assert.Equal(t, "TC3-HMAC-SHA256 Credential=AKIDexample/"+date+"/hunyuan/tc3_request, SignedHeaders=content-type;host;x-tc-action, Signature="+
		common.HmacSha256(stringToSign, key), received.Header.Get("Authorization"))
}
