package minimax

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

type MiniMaxTTSRequest struct {
	Model             string             `json:"model"`
	Text              string             `json:"text"`
	Stream            bool               `json:"stream,omitempty"`
	StreamOptions     *StreamOptions     `json:"stream_options,omitempty"`
	VoiceSetting      VoiceSetting       `json:"voice_setting"`
	PronunciationDict *PronunciationDict `json:"pronunciation_dict,omitempty"`
	AudioSetting      *AudioSetting      `json:"audio_setting,omitempty"`
	TimbreWeights     []TimbreWeight     `json:"timbre_weights,omitempty"`
	LanguageBoost     string             `json:"language_boost,omitempty"`
	VoiceModify       *VoiceModify       `json:"voice_modify,omitempty"`
	SubtitleEnable    bool               `json:"subtitle_enable,omitempty"`
	OutputFormat      string             `json:"output_format,omitempty"`
	AigcWatermark     bool               `json:"aigc_watermark,omitempty"`
}

type StreamOptions struct {
	ExcludeAggregatedAudio bool `json:"exclude_aggregated_audio,omitempty"`
}

type VoiceSetting struct {
	VoiceID           string  `json:"voice_id"`
	Speed             float64 `json:"speed,omitempty"`
	Vol               float64 `json:"vol,omitempty"`
	Pitch             int     `json:"pitch,omitempty"`
	Emotion           string  `json:"emotion,omitempty"`
	TextNormalization bool    `json:"text_normalization,omitempty"`
	LatexRead         bool    `json:"latex_read,omitempty"`
}

type PronunciationDict struct {
	Tone []string `json:"tone,omitempty"`
}

type AudioSetting struct {
	SampleRate int    `json:"sample_rate,omitempty"`
	Bitrate    int    `json:"bitrate,omitempty"`
	Format     string `json:"format,omitempty"`
	Channel    int    `json:"channel,omitempty"`
	ForceCbr   bool   `json:"force_cbr,omitempty"`
}

type TimbreWeight struct {
	VoiceID string `json:"voice_id"`
	Weight  int    `json:"weight"`
}

type VoiceModify struct {
	Pitch        int    `json:"pitch,omitempty"`
	Intensity    int    `json:"intensity,omitempty"`
	Timbre       int    `json:"timbre,omitempty"`
	SoundEffects string `json:"sound_effects,omitempty"`
}

type MiniMaxTTSResponse struct {
	Data      MiniMaxTTSData   `json:"data"`
	ExtraInfo MiniMaxExtraInfo `json:"extra_info"`
	TraceID   string           `json:"trace_id"`
	BaseResp  MiniMaxBaseResp  `json:"base_resp"`
}

type MiniMaxTTSData struct {
	Audio  string `json:"audio"`
	Status int    `json:"status"`
}

type MiniMaxExtraInfo struct {
	UsageCharacters int64 `json:"usage_characters"`
}

type MiniMaxBaseResp struct {
	StatusCode int64  `json:"status_code"`
	StatusMsg  string `json:"status_msg"`
}

// contextKeyTTSAudioFormat holds the audio_setting.format of the speech
// request sent upstream, so the response is served with its Content-Type.
const contextKeyTTSAudioFormat = "minimax_tts_audio_format"

// miniMaxAudioContentTypes maps each audio container MiniMax T2A v2 encodes
// (audio_setting.format) to the Content-Type it is served with.
var miniMaxAudioContentTypes = map[string]string{
	"mp3":  "audio/mpeg",
	"wav":  "audio/wav",
	"flac": "audio/flac",
	"pcm":  "audio/pcm",
}

// defaultMiniMaxVoiceMapping sends each of OpenAI's 13 built-in speech voices
// (alloy … cedar, as the OpenAI SDK lists them) as a MiniMax Mandarin system
// voice of a similar character, and "default" is the voice of a request that
// names none. Every ID is a row of both MiniMax system voice lists,
// https://platform.minimax.io/docs/faq/system-voice-id and
// https://platform.minimaxi.com/docs/faq/system-voice-id, spelled as there
// (MiniMax IDs are case-sensitive). OpenAI publishes no character for its
// voices, so the pairings follow how they are commonly described. The web
// console's MINIMAX_BUILTIN_VOICE_MAPPING mirrors this table.
var defaultMiniMaxVoiceMapping = map[string]string{
	"alloy":   "Chinese (Mandarin)_News_Anchor",            // 新闻女声
	"ash":     "Chinese (Mandarin)_Gentle_Youth",           // 温润青年
	"ballad":  "Chinese (Mandarin)_Lyrical_Voice",          // 抒情男声
	"coral":   "Chinese (Mandarin)_Warm_Bestie",            // 温暖闺蜜
	"echo":    "Chinese (Mandarin)_Gentleman",              // 温润男声
	"fable":   "Chinese (Mandarin)_Radio_Host",             // 电台男主播
	"nova":    "Chinese (Mandarin)_Crisp_Girl",             // 清脆少女
	"onyx":    "Chinese (Mandarin)_Reliable_Executive",     // 沉稳高管
	"sage":    "Chinese (Mandarin)_Wise_Women",             // 阅历姐姐
	"shimmer": "Chinese (Mandarin)_Gentle_Senior",          // 温柔学姐
	"verse":   "Chinese (Mandarin)_Unrestrained_Young_Man", // 不羁青年
	"marin":   "Chinese (Mandarin)_Sweet_Lady",             // 甜美女声
	"cedar":   "Chinese (Mandarin)_Male_Announcer",         // 播报男声
	"default": "Chinese (Mandarin)_News_Anchor",            // 新闻女声
}

// miniMaxVoiceID is the MiniMax voice_id an OpenAI-format speech request is
// sent with. Its voice, trimmed and lower-cased ("default" when it names
// none), is looked up in the channel's mapping, whose names match ignoring
// case and surrounding spaces, then in defaultMiniMaxVoiceMapping; a voice
// in neither is sent as written, trimmed, since MiniMax IDs are
// case-sensitive.
func miniMaxVoiceID(voice string, channelMapping map[string]string) string {
	voice = strings.TrimSpace(voice)
	key := strings.ToLower(voice)
	if voice == "" {
		key = "default"
	}
	for name, voiceID := range channelMapping {
		if strings.ToLower(strings.TrimSpace(name)) == key {
			return strings.TrimSpace(voiceID)
		}
	}
	if voiceID, ok := defaultMiniMaxVoiceMapping[key]; ok {
		return voiceID
	}
	return voice
}

func handleTTSResponse(c *gin.Context, resp *http.Response, info *relaycommon.RelayInfo) (usage any, err *types.NewAPIError) {
	defer resp.Body.Close()
	body, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return nil, types.NewErrorWithStatusCode(
			fmt.Errorf("failed to read minimax response: %w", readErr),
			types.ErrorCodeReadResponseBodyFailed,
			http.StatusInternalServerError,
		)
	}

	// Parse response
	var minimaxResp MiniMaxTTSResponse
	if unmarshalErr := common.Unmarshal(body, &minimaxResp); unmarshalErr != nil {
		return nil, types.NewErrorWithStatusCode(
			fmt.Errorf("failed to unmarshal minimax TTS response: %w", unmarshalErr),
			types.ErrorCodeBadResponseBody,
			http.StatusInternalServerError,
		)
	}

	// Check base_resp status code
	if minimaxResp.BaseResp.StatusCode != 0 {
		return nil, types.NewErrorWithStatusCode(
			fmt.Errorf("minimax TTS error: %d - %s", minimaxResp.BaseResp.StatusCode, minimaxResp.BaseResp.StatusMsg),
			types.ErrorCodeBadResponse,
			http.StatusBadRequest,
		)
	}

	// Check if we have audio data
	if minimaxResp.Data.Audio == "" {
		return nil, types.NewErrorWithStatusCode(
			fmt.Errorf("no audio data in minimax TTS response"),
			types.ErrorCodeBadResponse,
			http.StatusBadRequest,
		)
	}

	if strings.HasPrefix(minimaxResp.Data.Audio, "http") {
		// output_format "url", asked for through metadata: the client follows
		// the redirect to MiniMax's file, which stays valid for 24 hours.
		c.Redirect(http.StatusFound, minimaxResp.Data.Audio)
	} else {
		// Handle hex-encoded audio data
		audioData, decodeErr := hex.DecodeString(minimaxResp.Data.Audio)
		if decodeErr != nil {
			return nil, types.NewErrorWithStatusCode(
				fmt.Errorf("failed to decode hex audio data: %w", decodeErr),
				types.ErrorCodeBadResponse,
				http.StatusInternalServerError,
			)
		}

		contentType, ok := miniMaxAudioContentTypes[c.GetString(contextKeyTTSAudioFormat)]
		if !ok {
			// A container set through metadata that this list does not know.
			contentType = "application/octet-stream"
		}
		c.Data(http.StatusOK, contentType, audioData)
	}

	usage = &dto.Usage{
		PromptTokens:     info.GetEstimatePromptTokens(),
		CompletionTokens: 0,
		TotalTokens:      int(minimaxResp.ExtraInfo.UsageCharacters),
	}

	return usage, nil
}

func handleChatCompletionResponse(c *gin.Context, resp *http.Response, info *relaycommon.RelayInfo) (usage any, err *types.NewAPIError) {
	body, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return nil, types.NewErrorWithStatusCode(
			errors.New("failed to read minimax response"),
			types.ErrorCodeReadResponseBodyFailed,
			http.StatusInternalServerError,
		)
	}
	defer resp.Body.Close()

	// Set response headers
	for key, values := range resp.Header {
		if !service.ShouldCopyUpstreamHeader(c, key, values) {
			continue
		}
		for _, value := range values {
			c.Header(key, value)
		}
	}

	c.Data(resp.StatusCode, "application/json", body)
	return nil, nil
}
