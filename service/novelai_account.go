package service

import (
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"

	"github.com/bytedance/gopkg/util/gopool"
)

// novelAINoticeRunner sends the root notices of a reading write, off the
// writer's path. Tests run them in place.
var novelAINoticeRunner = gopool.Go

// RecordNovelAIReadings stores readings of a NovelAI channel's keys (see
// model.UpdateChannelNovelAIAccount): the relay's, a 402's mark, a channel
// test's and a balance update's. A key that enters used_up, or whose
// subscription stops being active, with this write sends root one notice of
// each kind for the channel. With no updates it recomputes the balance after
// the keys changed.
func RecordNovelAIReadings(channelID int, updates []model.NovelAIReadingUpdate) (model.NovelAIAccountWrite, error) {
	write, err := model.UpdateChannelNovelAIAccount(channelID, updates, time.Now())
	if err != nil {
		common.SysError(common.LogText("failed to store the NovelAI account reading of channel #%d: %v", channelID, err))
		return write, err
	}
	if len(write.CrossedUsedUp) > 0 || len(write.CrossedInactive) > 0 {
		novelAINoticeRunner(func() { notifyNovelAIAccount(channelID, write) })
	}
	return write, nil
}

// notifyNovelAIAccount tells root which keys of the channel crossed into
// used_up or out of an active subscription. Keys are named by their 1-based
// number, as the console shows them, never by their value.
func notifyNovelAIAccount(channelID int, write model.NovelAIAccountWrite) {
	data := map[string]any{"Name": write.Name, "Id": channelID}
	if len(write.CrossedUsedUp) > 0 {
		notifyType := fmt.Sprintf("novelai_v5_used_up_%d", channelID)
		params := map[string]any{"Name": write.Name, "Id": channelID, "Keys": novelAIKeyNumbers(write.CrossedUsedUp),
			"UsedUp": write.Summary.KeysUsedUp, "Total": write.Summary.KeysEnabled, "Refill": ""}
		sent := NotifyRootUsers(notifyType, func(lang string) (string, string) {
			content := maps.Clone(params)
			if wait := time.Until(time.Unix(write.Summary.RecoverAt, 0)); write.Summary.RecoverAt > 0 && wait > 0 {
				content["Refill"] = i18n.Translate(lang, i18n.MsgNovelAIV5UsedUpRefill, map[string]any{"Wait": novelAIWaitText(lang, wait)})
			}
			return i18n.Translate(lang, i18n.MsgNovelAIV5UsedUpSubject, data), i18n.Translate(lang, i18n.MsgNovelAIV5UsedUpContent, content)
		})
		if sent == 0 {
			common.SysLog(common.LogText("NovelAI channel #%d: no root user accepted the notice %s", channelID, notifyType))
		}
	}
	if len(write.CrossedInactive) > 0 {
		notifyType := fmt.Sprintf("novelai_subscription_inactive_%d", channelID)
		params := map[string]any{"Name": write.Name, "Id": channelID, "Keys": novelAIKeyNumbers(write.CrossedInactive)}
		sent := NotifyRootUsers(notifyType, func(lang string) (string, string) {
			return i18n.Translate(lang, i18n.MsgNovelAISubscriptionInactiveSubject, data), i18n.Translate(lang, i18n.MsgNovelAISubscriptionInactiveContent, params)
		})
		if sent == 0 {
			common.SysLog(common.LogText("NovelAI channel #%d: no root user accepted the notice %s", channelID, notifyType))
		}
	}
}

// novelAIKeyNumbers names keys by their 1-based numbers: "#2, #5".
func novelAIKeyNumbers(indexes []int) string {
	names := make([]string, len(indexes))
	for i, index := range indexes {
		names[i] = fmt.Sprintf("#%d", index+1)
	}
	return strings.Join(names, ", ")
}

// novelAIWaitText is a wait in lang, as the relay tells users theirs: whole
// minutes rounded up below an hour, whole hours rounded to the nearest
// otherwise.
func novelAIWaitText(lang string, wait time.Duration) string {
	minutes := int((wait + time.Minute - 1) / time.Minute)
	if minutes < 60 {
		return i18n.Translate(lang, i18n.MsgNovelAIWaitMinutes, map[string]any{"Count": minutes})
	}
	return i18n.Translate(lang, i18n.MsgNovelAIWaitHours, map[string]any{"Count": (minutes + 30) / 60})
}
