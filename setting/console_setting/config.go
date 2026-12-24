package console_setting

import (
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/config"
)

// The most characters (UTF-16 code units, as JavaScript counts them) an
// announcement may have is a setting within these bounds.
const (
	defaultAnnouncementMaxLength = 2000
	minAnnouncementMaxLength     = 1
	maxAnnouncementMaxLength     = 20000
)

// BannerContentOptionKey is the option that holds the banner notice's text.
const BannerContentOptionKey = "console_setting.banner_content"

// maxBannerLength is the most characters (UTF-16 code units, as JavaScript
// counts them) the banner notice may have. The settings page has the same
// limit.
const maxBannerLength = 500

// NoticePopupSourceAnnouncement is the popup source of a popup published from
// an announcement; any other value means the System Notice.
const NoticePopupSourceAnnouncement = "announcement"

type ConsoleSetting struct {
	ApiInfo              string `json:"api_info"`              // 控制台 API 信息 (JSON 数组字符串)
	UptimeKumaGroups     string `json:"uptime_kuma_groups"`    // Uptime Kuma 分组配置 (JSON 数组字符串)
	Announcements        string `json:"announcements"`         // 系统公告 (JSON 数组字符串)
	FAQ                  string `json:"faq"`                   // 常见问题 (JSON 数组字符串)
	ApiInfoEnabled       bool   `json:"api_info_enabled"`      // 是否启用 API 信息面板
	UptimeKumaEnabled    bool   `json:"uptime_kuma_enabled"`   // 是否启用 Uptime Kuma 面板
	AnnouncementsEnabled bool   `json:"announcements_enabled"` // 是否启用系统公告面板
	FAQEnabled           bool   `json:"faq_enabled"`           // 是否启用常见问答面板

	AnnouncementMaxLength int `json:"announcement_max_length"` // 单条公告最多字符数 (1-20000)

	NoticePopupEnabled     bool  `json:"notice_popup_enabled"`      // show the forced popup
	NoticePopupRevision    int64 `json:"notice_popup_revision"`     // set only by publishing; 0 = never published
	NoticePopupPublishedAt int64 `json:"notice_popup_published_at"` // unix seconds of the last publish
	// The three below are set only by publishing. The popup shows the System
	// Notice unless it was published from an announcement: then it shows the
	// snapshot of that announcement's content taken at publish time.
	NoticePopupSource         string `json:"notice_popup_source"`          // "" (System Notice) or NoticePopupSourceAnnouncement
	NoticePopupContent        string `json:"notice_popup_content"`         // the announcement snapshot; "" for the System Notice
	NoticePopupAnnouncementId int64  `json:"notice_popup_announcement_id"` // the id of the published announcement; 0 for the System Notice

	// The banner notice is a line of plain text every page shows under its
	// header, without a close button. See LiveBanner.
	BannerEnabled bool   `json:"banner_enabled"`
	BannerContent string `json:"banner_content"`
}

// 默认配置
var defaultConsoleSetting = ConsoleSetting{
	ApiInfo:              "",
	UptimeKumaGroups:     "",
	Announcements:        "",
	FAQ:                  "",
	ApiInfoEnabled:       true,
	UptimeKumaEnabled:    true,
	AnnouncementsEnabled: true,
	FAQEnabled:           true,

	AnnouncementMaxLength: defaultAnnouncementMaxLength,

	NoticePopupEnabled:        false,
	NoticePopupRevision:       0,
	NoticePopupPublishedAt:    0,
	NoticePopupSource:         "",
	NoticePopupContent:        "",
	NoticePopupAnnouncementId: 0,

	BannerEnabled: false,
	BannerContent: "",
}

// 全局实例
var consoleSetting = defaultConsoleSetting

func init() {
	// 注册到全局配置管理器，键名为 console_setting
	config.GlobalConfig.Register("console_setting", &consoleSetting)
}

// GetConsoleSetting 获取 ConsoleSetting 配置实例
func GetConsoleSetting() *ConsoleSetting {
	return &consoleSetting
}

// announcementMaxLength is the most characters an announcement may have: the
// setting when it is within bounds (a hand-edited row may not be), else the
// default. It takes common.OptionMapRWMutex for reading, under which the
// setting is written, so a caller that holds that lock must not call it.
func announcementMaxLength() int {
	common.OptionMapRWMutex.RLock()
	limit := consoleSetting.AnnouncementMaxLength
	common.OptionMapRWMutex.RUnlock()
	if limit < minAnnouncementMaxLength || limit > maxAnnouncementMaxLength {
		return defaultAnnouncementMaxLength
	}
	return limit
}

// LiveBanner is the banner notice every page shows now, or "" while there is
// none: the switch is off or the text is blank. The caller holds
// common.OptionMapRWMutex, under which the settings are written.
func (cs *ConsoleSetting) LiveBanner() string {
	if !cs.BannerEnabled {
		return ""
	}
	return strings.TrimSpace(cs.BannerContent)
}
