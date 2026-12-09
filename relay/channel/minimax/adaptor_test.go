package minimax

import (
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMain sets gin's mode once: the parallel tests below read it.
func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	os.Exit(m.Run())
}

func TestGetRequestURLForImageGeneration(t *testing.T) {
	t.Parallel()

	info := &relaycommon.RelayInfo{
		RelayMode: relayconstant.RelayModeImagesGenerations,
		ChannelMeta: &relaycommon.ChannelMeta{
			ChannelBaseUrl: "https://api.minimax.chat",
		},
	}

	got, err := GetRequestURL(info)
	if err != nil {
		t.Fatalf("GetRequestURL returned error: %v", err)
	}

	want := "https://api.minimax.chat/v1/image_generation"
	if got != want {
		t.Fatalf("GetRequestURL() = %q, want %q", got, want)
	}
}

func TestConvertImageRequest(t *testing.T) {
	t.Parallel()

	adaptor := &Adaptor{}
	info := &relaycommon.RelayInfo{
		RelayMode:       relayconstant.RelayModeImagesGenerations,
		OriginModelName: "image-01",
	}
	request := dto.ImageRequest{
		Model:          "image-01",
		Prompt:         "a red fox in snowfall",
		Size:           "1536x1024",
		ResponseFormat: "url",
		N:              uintPtr(2),
	}

	got, err := adaptor.ConvertImageRequest(gin.CreateTestContextOnly(httptest.NewRecorder(), gin.New()), info, request)
	if err != nil {
		t.Fatalf("ConvertImageRequest returned error: %v", err)
	}

	body, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("json.Marshal returned error: %v", err)
	}

	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("json.Unmarshal returned error: %v", err)
	}

	if payload["model"] != "image-01" {
		t.Fatalf("model = %#v, want %q", payload["model"], "image-01")
	}
	if payload["prompt"] != request.Prompt {
		t.Fatalf("prompt = %#v, want %q", payload["prompt"], request.Prompt)
	}
	if payload["n"] != float64(2) {
		t.Fatalf("n = %#v, want 2", payload["n"])
	}
	if payload["aspect_ratio"] != "3:2" {
		t.Fatalf("aspect_ratio = %#v, want %q", payload["aspect_ratio"], "3:2")
	}
	if payload["response_format"] != "url" {
		t.Fatalf("response_format = %#v, want %q", payload["response_format"], "url")
	}
}

func TestDoResponseForImageGeneration(t *testing.T) {
	t.Parallel()

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)

	info := &relaycommon.RelayInfo{
		RelayMode: relayconstant.RelayModeImagesGenerations,
		StartTime: time.Unix(1700000000, 0),
	}
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       httptest.NewRecorder().Result().Body,
	}
	resp.Body = ioNopCloser(`{"data":{"image_urls":["https://example.com/minimax.png"]}}`)

	adaptor := &Adaptor{}
	usage, err := adaptor.DoResponse(c, resp, info)
	if err != nil {
		t.Fatalf("DoResponse returned error: %v", err)
	}
	if usage == nil {
		t.Fatalf("DoResponse returned nil usage")
	}

	body := recorder.Body.String()
	if !strings.Contains(body, `"url":"https://example.com/minimax.png"`) {
		t.Fatalf("response body = %s, want OpenAI image response with image URL", body)
	}
	if strings.Contains(body, `"image_urls"`) {
		t.Fatalf("response body = %s, should not expose raw MiniMax image_urls payload", body)
	}
}

type nopReadCloser struct {
	*strings.Reader
}

func (n nopReadCloser) Close() error {
	return nil
}

func ioNopCloser(body string) nopReadCloser {
	return nopReadCloser{Reader: strings.NewReader(body)}
}

func uintPtr(v uint) *uint {
	return &v
}

func TestConvertAudioRequestForSpeech(t *testing.T) {
	t.Parallel()

	speed := 1.25
	// model is the mapped model; voice and speed carry over unchanged.
	const prefix = `"model":"speech-02-hd","text":"你好","voice_setting":{"voice_id":"male-qn-qingse","speed":1.25}`
	// mp3Voice is the body of an mp3 request sent to MiniMax with voiceID.
	mp3Voice := func(voiceID string) string {
		return `{"model":"speech-02-hd","text":"你好","voice_setting":{"voice_id":"` + voiceID + `","speed":1.25},"audio_setting":{"format":"mp3"},"output_format":"hex"}`
	}
	tests := []struct {
		name string
		// voice is the request's voice; nil sends male-qn-qingse, a MiniMax
		// ID in neither table.
		voice *string
		// voiceMapping is the channel's minimax_voice_mapping.
		voiceMapping   map[string]string
		responseFormat string
		metadata       string
		want           string
	}{
		{name: "default", responseFormat: "", want: `{` + prefix + `,"audio_setting":{"format":"mp3"},"output_format":"hex"}`},
		{name: "mp3", responseFormat: "mp3", want: `{` + prefix + `,"audio_setting":{"format":"mp3"},"output_format":"hex"}`},
		{name: "wav", responseFormat: "wav", want: `{` + prefix + `,"audio_setting":{"format":"wav"},"output_format":"hex"}`},
		{name: "flac", responseFormat: "flac", want: `{` + prefix + `,"audio_setting":{"format":"flac"},"output_format":"hex"}`},
		{name: "pcm at OpenAI's 24 kHz", responseFormat: "pcm", want: `{` + prefix + `,"audio_setting":{"format":"pcm","sample_rate":24000},"output_format":"hex"}`},
		{name: "opus becomes mp3", responseFormat: "opus", want: `{` + prefix + `,"audio_setting":{"format":"mp3"},"output_format":"hex"}`},
		{name: "aac becomes mp3", responseFormat: "aac", want: `{` + prefix + `,"audio_setting":{"format":"mp3"},"output_format":"hex"}`},
		{
			name:           "metadata asks for url delivery",
			responseFormat: "mp3",
			metadata:       `{"output_format":"url"}`,
			want:           `{` + prefix + `,"audio_setting":{"format":"mp3"},"output_format":"url"}`,
		},
		{
			name:           "response_format url keeps url delivery under a metadata container",
			responseFormat: "url",
			metadata:       `{"audio_setting":{"format":"wav"}}`,
			want:           `{` + prefix + `,"audio_setting":{"format":"wav"},"output_format":"url"}`,
		},
		{
			name:           "metadata container in output_format is not sent",
			responseFormat: "wav",
			metadata:       `{"output_format":"mp3"}`,
			want:           `{` + prefix + `,"audio_setting":{"format":"wav"},"output_format":"hex"}`,
		},
		{
			name:           "metadata audio_setting merges over the mapped format",
			responseFormat: "wav",
			metadata:       `{"audio_setting":{"sample_rate":44100,"bitrate":256000}}`,
			want:           `{` + prefix + `,"audio_setting":{"format":"wav","sample_rate":44100,"bitrate":256000},"output_format":"hex"}`,
		},
		{
			name:           "metadata audio_setting format wins",
			responseFormat: "mp3",
			metadata:       `{"audio_setting":{"format":"FLAC"},"language_boost":"auto"}`,
			want:           `{` + prefix + `,"audio_setting":{"format":"flac"},"language_boost":"auto","output_format":"hex"}`,
		},
		{
			name:           "pcm's 24 kHz is not kept when metadata picks another container",
			responseFormat: "pcm",
			metadata:       `{"audio_setting":{"format":"mp3"}}`,
			want:           `{` + prefix + `,"audio_setting":{"format":"mp3"},"output_format":"hex"}`,
		},
		{name: "OpenAI voice sent as its built-in MiniMax voice", voice: new("nova"), want: mp3Voice("Chinese (Mandarin)_Crisp_Girl")},
		{name: "OpenAI voice matched ignoring case and spaces", voice: new("Alloy "), want: mp3Voice("Chinese (Mandarin)_News_Anchor")},
		{name: "MiniMax ID in no table sent with its case", voice: new("English_Graceful_Lady"), want: mp3Voice("English_Graceful_Lady")},
		{name: "no voice sent as the built-in default", voice: new(""), want: mp3Voice("Chinese (Mandarin)_News_Anchor")},
		{
			name:         "channel entry overrides the built-in one",
			voice:        new("alloy"),
			voiceMapping: map[string]string{"alloy": "female-shaonv"},
			want:         mp3Voice("female-shaonv"),
		},
		{
			name:         "channel adds a name of its own, voice ID trimmed",
			voice:        new("narrator"),
			voiceMapping: map[string]string{"narrator": " audiobook_male_1 "},
			want:         mp3Voice("audiobook_male_1"),
		},
		{
			name:         "channel name matched ignoring case and spaces",
			voice:        new("SHIMMER"),
			voiceMapping: map[string]string{" Shimmer ": "female-tianmei"},
			want:         mp3Voice("female-tianmei"),
		},
		{
			name:         "channel mapping keeps the built-in voices it does not name",
			voice:        new("onyx"),
			voiceMapping: map[string]string{"narrator": "audiobook_male_1"},
			want:         mp3Voice("Chinese (Mandarin)_Reliable_Executive"),
		},
		{
			name:         "channel default is the voice of a request without one",
			voice:        new(" "),
			voiceMapping: map[string]string{"Default": "male-qn-jingying"},
			want:         mp3Voice("male-qn-jingying"),
		},
		{
			// The voice is mapped before metadata merges, so a voice_id in
			// metadata is sent as written even when it is a mapped name.
			name:         "metadata voice_id wins over the mapped voice and is not mapped itself",
			voice:        new("alloy"),
			voiceMapping: map[string]string{"alloy": "female-shaonv"},
			metadata:     `{"voice_setting":{"voice_id":"alloy"}}`,
			want:         mp3Voice("alloy"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			info := &relaycommon.RelayInfo{
				RelayMode:       relayconstant.RelayModeAudioSpeech,
				OriginModelName: "tts-1",
				ChannelMeta: &relaycommon.ChannelMeta{
					ChannelOtherSettings: dto.ChannelOtherSettings{MiniMaxVoiceMapping: tt.voiceMapping},
				},
			}
			voice := "male-qn-qingse"
			if tt.voice != nil {
				voice = *tt.voice
			}
			request := dto.AudioRequest{
				Model:          "speech-02-hd",
				Input:          "你好",
				Voice:          voice,
				Speed:          &speed,
				ResponseFormat: tt.responseFormat,
				Metadata:       json.RawMessage(tt.metadata),
			}

			reader, err := (&Adaptor{}).ConvertAudioRequest(c, info, request)
			require.NoError(t, err)
			body, err := io.ReadAll(reader)
			require.NoError(t, err)
			assert.JSONEq(t, tt.want, string(body))
		})
	}
}

func TestDoResponseForSpeech(t *testing.T) {
	t.Parallel()

	audio := []byte("ID3\x04\x00fake audio")
	hexBody := `{"data":{"audio":"` + hex.EncodeToString(audio) + `","status":2},"extra_info":{"usage_characters":7,"audio_format":"mp3"},"trace_id":"t-1","base_resp":{"status_code":0,"status_msg":"success"}}`
	const fileURL = "https://minimax-algeng-chat-tts.example.com/audio/t-1.mp3"
	urlBody := `{"data":{"audio":"` + fileURL + `","status":2},"extra_info":{"usage_characters":7},"trace_id":"t-1","base_resp":{"status_code":0,"status_msg":"success"}}`

	tests := []struct {
		name            string
		responseFormat  string
		metadata        string
		upstreamBody    string
		wantStatus      int
		wantContentType string
		wantBody        []byte
		wantLocation    string
	}{
		{name: "default mp3", upstreamBody: hexBody, wantStatus: http.StatusOK, wantContentType: "audio/mpeg", wantBody: audio},
		{name: "wav", responseFormat: "wav", upstreamBody: hexBody, wantStatus: http.StatusOK, wantContentType: "audio/wav", wantBody: audio},
		{name: "flac", responseFormat: "flac", upstreamBody: hexBody, wantStatus: http.StatusOK, wantContentType: "audio/flac", wantBody: audio},
		{name: "pcm", responseFormat: "pcm", upstreamBody: hexBody, wantStatus: http.StatusOK, wantContentType: "audio/pcm", wantBody: audio},
		{name: "opus is served as mp3", responseFormat: "opus", upstreamBody: hexBody, wantStatus: http.StatusOK, wantContentType: "audio/mpeg", wantBody: audio},
		{
			name:            "metadata audio_setting format",
			responseFormat:  "mp3",
			metadata:        `{"audio_setting":{"format":"WAV"}}`,
			upstreamBody:    hexBody,
			wantStatus:      http.StatusOK,
			wantContentType: "audio/wav",
			wantBody:        audio,
		},
		{
			name:           "metadata url delivery redirects",
			responseFormat: "mp3",
			metadata:       `{"output_format":"url"}`,
			upstreamBody:   urlBody,
			wantStatus:     http.StatusFound,
			wantLocation:   fileURL,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/audio/speech", nil)
			info := &relaycommon.RelayInfo{
				RelayMode:   relayconstant.RelayModeAudioSpeech,
				ChannelMeta: &relaycommon.ChannelMeta{},
			}
			adaptor := &Adaptor{}
			_, err := adaptor.ConvertAudioRequest(c, info, dto.AudioRequest{
				Model:          "speech-02-hd",
				Input:          "你好",
				Voice:          "male-qn-qingse",
				ResponseFormat: tt.responseFormat,
				Metadata:       json.RawMessage(tt.metadata),
			})
			require.NoError(t, err)

			resp := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: ioNopCloser(tt.upstreamBody)}
			usage, apiErr := adaptor.DoResponse(c, resp, info)
			require.Nil(t, apiErr)
			// gin sends a status no body was written with when the request ends.
			c.Writer.WriteHeaderNow()
			require.IsType(t, &dto.Usage{}, usage)
			assert.Equal(t, 7, usage.(*dto.Usage).TotalTokens)

			assert.Equal(t, tt.wantStatus, recorder.Code)
			if tt.wantLocation != "" {
				assert.Equal(t, tt.wantLocation, recorder.Header().Get("Location"))
				return
			}
			assert.Equal(t, tt.wantContentType, recorder.Header().Get("Content-Type"))
			assert.Equal(t, tt.wantBody, recorder.Body.Bytes())
		})
	}
}

func TestDoResponseForSpeechUpstreamError(t *testing.T) {
	t.Parallel()

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	info := &relaycommon.RelayInfo{RelayMode: relayconstant.RelayModeAudioSpeech}
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       ioNopCloser(`{"trace_id":"t-2","base_resp":{"status_code":2013,"status_msg":"invalid params, param 'output_format' only supports 'hex' and 'url'"}}`),
	}

	usage, apiErr := (&Adaptor{}).DoResponse(c, resp, info)
	require.NotNil(t, apiErr)
	assert.Nil(t, usage)
	assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)
	// An upstream error, not a channel error: channel errors disable the
	// channel whatever the operator's settings.
	assert.Equal(t, types.ErrorCodeBadResponse, apiErr.GetErrorCode())
	assert.Equal(t, "minimax TTS error: 2013 - invalid params, param 'output_format' only supports 'hex' and 'url'", apiErr.Error())
	assert.False(t, c.Writer.Written())
}
