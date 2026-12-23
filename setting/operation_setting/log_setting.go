package operation_setting

import (
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/config"

	"github.com/rivo/uniseg"
)

const (
	LogMaxRangeDaysOptionKey = "log_setting.max_range_days"
	LogRejectTextsOptionKey  = "log_setting.reject_texts"

	maxLogRejectLabelLength       = 20
	maxLogRejectExplanationLength = 500
)

// logRejectCodes are the reasons an administrator can write texts for: every
// other.reject_code a usage log can have (publicRejectCode in model).
var logRejectCodes = []string{"refusal", "content_filter", "prompt_blocked", "empty_answer"}

// LogRejectText is what the web console shows instead of its own text for a
// reason. An empty field keeps the console's text.
type LogRejectText struct {
	// Label is one line, for the log list and the exported file.
	Label string `json:"label,omitempty"`
	// Explanation may have line breaks, for the log details.
	Explanation string `json:"explanation,omitempty"`
}

// LogSetting is what regular users can reach in usage logs, and what the logs
// say about an answer without output.
type LogSetting struct {
	// UserExportEnabled lets regular users export their own usage logs.
	// Administrators can always export.
	UserExportEnabled bool `json:"user_export_enabled"`
	// MaxRangeDays is the longest time range a user can search in their logs
	// and dashboard, and the longest range any export can cover.
	MaxRangeDays int `json:"max_range_days"`
	// RejectTexts holds the administrator's texts by reject code. A saved
	// value replaces the map, so readers need no lock.
	RejectTexts map[string]LogRejectText `json:"reject_texts"`
}

var logSetting = LogSetting{
	UserExportEnabled: true,
	MaxRangeDays:      365,
	RejectTexts:       map[string]LogRejectText{},
}

func init() {
	config.GlobalConfig.Register("log_setting", &logSetting)
}

func GetLogSetting() *LogSetting {
	return &logSetting
}

func (s *LogSetting) MaxRangeSeconds() int64 {
	return int64(max(s.MaxRangeDays, 1)) * 24 * 60 * 60
}

func ValidateLogMaxRangeDays(value string) error {
	days, err := strconv.Atoi(value)
	if err != nil || days < 1 {
		return common.NewMessage("The longest log time range must be at least 1 day")
	}
	return nil
}

// NormalizeLogRejectTexts checks the texts an administrator saves and returns
// their stored form: a JSON object without empty texts.
func NormalizeLogRejectTexts(value string) (string, error) {
	var inputs map[string]LogRejectText
	if err := common.UnmarshalJsonStr(value, &inputs); err != nil {
		return "", common.NewMessage("The texts for answers without output must be a JSON object")
	}
	texts := make(map[string]LogRejectText, len(inputs))
	for code, input := range inputs {
		if !slices.Contains(logRejectCodes, code) {
			return "", common.NewMessage("Unknown reason for an answer without output: {{reason}}", map[string]any{"reason": code})
		}
		text := LogRejectText{
			Label:       strings.ReplaceAll(cleanLogRejectText(input.Label), "\n", " "),
			Explanation: cleanLogRejectText(input.Explanation),
		}
		if !fitsLogRejectText(text.Label, maxLogRejectLabelLength) {
			return "", common.NewMessage("The short title for {{reason}} can have at most {{max}} characters", map[string]any{"reason": code, "max": maxLogRejectLabelLength})
		}
		if !fitsLogRejectText(text.Explanation, maxLogRejectExplanationLength) {
			return "", common.NewMessage("The explanation for {{reason}} can have at most {{max}} characters", map[string]any{"reason": code, "max": maxLogRejectExplanationLength})
		}
		if text != (LogRejectText{}) {
			texts[code] = text
		}
	}
	data, err := common.Marshal(texts)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// cleanLogRejectText keeps line breaks as \n, turns tabs into spaces, drops
// the other control characters and trims the text. Zero-width spaces are
// trimmed too, so a text nobody can see counts as empty.
func cleanLogRejectText(text string) string {
	text = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\u2028", "\n", "\u2029", "\n", "\t", " ").Replace(text)
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' {
			return -1
		}
		return r
	}, text)
	return strings.TrimFunc(text, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune("\u200b\u2060\ufeff", r)
	})
}

// fitsLogRejectText counts the characters a reader sees, so an emoji made of
// several code points is one. Code points are bounded as well, because any
// number of combining marks can pile up on one character; 12 leaves room for
// the longest emoji, which have 10.
func fitsLogRejectText(text string, limit int) bool {
	return utf8.RuneCountInString(text) <= 12*limit && uniseg.GraphemeClusterCount(text) <= limit
}
