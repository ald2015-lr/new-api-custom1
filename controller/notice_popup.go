package controller

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/console_setting"

	"github.com/gin-gonic/gin"
	_ "golang.org/x/image/webp"
	"golang.org/x/sync/singleflight"
	"gorm.io/gorm"
)

const (
	noticePopupMaxNoticeBytes  = 128 << 10
	noticeImageMaxBytes        = 2 << 20
	noticeImageMaxSide         = 8192
	noticeImageMaxPixels       = 25_000_000
	noticeImageRetention       = 30 * 24 * time.Hour
	noticeImageCacheMaxEntries = 16
	noticeImageCacheMaxBytes   = 32 << 20
	etagVersionNoticePopup     = "notice-popup:v1"
)

// The popup state lives in the console_setting module. Only publishing sets
// the revision, the publish time and the source; the switch is an ordinary
// option.
const (
	noticePopupEnabledOptionKey        = "console_setting.notice_popup_enabled"
	noticePopupRevisionOptionKey       = "console_setting.notice_popup_revision"
	noticePopupPublishedAtOptionKey    = "console_setting.notice_popup_published_at"
	noticePopupSourceOptionKey         = "console_setting.notice_popup_source"
	noticePopupContentOptionKey        = "console_setting.notice_popup_content"
	noticePopupAnnouncementIdOptionKey = "console_setting.notice_popup_announcement_id"
	announcementsOptionKey             = "console_setting.announcements"
	announcementMaxLengthOptionKey     = "console_setting.announcement_max_length"
)

// noticeImageExtensions is the URL extension of each image type an upload may
// have.
var noticeImageExtensions = map[string]string{
	"image/png":  "png",
	"image/jpeg": "jpg",
	"image/gif":  "gif",
	"image/webp": "webp",
}

// noticeImageFormats is the image.DecodeConfig format name of each image type
// an upload may have.
var noticeImageFormats = map[string]string{
	"image/png":  "png",
	"image/jpeg": "jpeg",
	"image/gif":  "gif",
	"image/webp": "webp",
}

var noticeImageNamePattern = regexp.MustCompile(`^([0-9a-f]{64})\.(png|jpg|gif|webp)$`)

// noticePopupPublishMu serializes publishes on this node, so two publishes
// never compute the same revision here.
var noticePopupPublishMu sync.Mutex

// announcementLimitMu makes the check and the write of the announcement list
// and of the announcement length limit one step at a time on this node, so a
// list longer than a limit saved at the same moment is never stored. Each
// check reads the other value from the database, which narrows the window
// between nodes to the time between that read and the write.
var announcementLimitMu sync.Mutex

// noticePopupSourceNotice names a popup that shows the System Notice, in the
// popup content and the publish audit; an announcement snapshot is
// console_setting.NoticePopupSourceAnnouncement.
const noticePopupSourceNotice = "notice"

// noticePopupContent is the popup visitors get: the System Notice, or the
// announcement snapshot, of the current revision. Source says which, so
// closing an announcement popup does not mark the Notice read in the bell.
type noticePopupContent struct {
	Revision    int64  `json:"revision"`
	PublishedAt int64  `json:"published_at"`
	Version     string `json:"version"`
	Content     string `json:"content"`
	Source      string `json:"source"`
}

// noticePopupState describes the live popup without its text: what
// /api/status sends as notice_popup and GET /api/notice/popup/state answers.
// A client compares it with the descriptor it holds to learn of a publish or
// a silent edit, then fetches the text from /api/notice/popup.
type noticePopupState struct {
	Revision    int64  `json:"revision"`
	PublishedAt int64  `json:"published_at"`
	Version     string `json:"version"`
}

func (p *noticePopupContent) state() noticePopupState {
	return noticePopupState{Revision: p.Revision, PublishedAt: p.PublishedAt, Version: p.Version}
}

// noticePopupText is the text the popup shows: the snapshot of the
// announcement it was published from, else the System Notice. The caller
// holds common.OptionMapRWMutex.
func noticePopupText(cs *console_setting.ConsoleSetting, notice string) string {
	if cs.NoticePopupSource == console_setting.NoticePopupSourceAnnouncement {
		return cs.NoticePopupContent
	}
	return notice
}

// liveNoticePopup is the popup of the current settings and Notice text, or
// nil while none is live: the switch is off, nothing was ever published, or
// the text the popup shows is blank. The caller holds
// common.OptionMapRWMutex.
func liveNoticePopup(cs *console_setting.ConsoleSetting, notice string) *noticePopupContent {
	content := noticePopupText(cs, notice)
	if !cs.NoticePopupEnabled || cs.NoticePopupRevision <= 0 || strings.TrimSpace(content) == "" {
		return nil
	}
	source := noticePopupSourceNotice
	if cs.NoticePopupSource == console_setting.NoticePopupSourceAnnouncement {
		source = console_setting.NoticePopupSourceAnnouncement
	}
	return &noticePopupContent{
		Revision:    cs.NoticePopupRevision,
		PublishedAt: cs.NoticePopupPublishedAt,
		Version:     noticePopupVersion(content),
		Content:     content,
		Source:      source,
	}
}

// noticePopupVersion identifies the popup text: the first 8 bytes of its
// SHA-256 as 16 lowercase hex characters. A silent edit ("Save notice")
// changes the version but not the revision, so a client can tell that the
// text it fetched is not the text the status it read described.
func noticePopupVersion(notice string) string {
	sum := sha256.Sum256([]byte(notice))
	return hex.EncodeToString(sum[:8])
}

// GetNoticePopup serves the live popup with its revision and version, or
// data null while none is live. It is the same for every visitor; the r and v
// query parameters only make the URL unique per revision and version.
func GetNoticePopup(c *gin.Context) {
	cs := console_setting.GetConsoleSetting()
	common.OptionMapRWMutex.RLock()
	popup := liveNoticePopup(cs, common.OptionMap["Notice"])
	common.OptionMapRWMutex.RUnlock()
	serveRevalidatedData(c, etagVersionNoticePopup, popup)
}

// GetNoticePopupState answers the descriptor of the live popup, the same
// value /api/status sends as notice_popup on this node, or data null while
// none is live. Open pages poll it, so it keeps the private no-store headers
// of every /api response: the URL never changes, and a shared cache that
// kept one answer would hide every later publish.
//
// Next to data the answer carries the banner notice as /api/status sends it
// (no banner field while none shows), so an open page learns of a changed or
// removed banner from this one poll.
func GetNoticePopupState(c *gin.Context) {
	cs := console_setting.GetConsoleSetting()
	common.OptionMapRWMutex.RLock()
	popup := liveNoticePopup(cs, common.OptionMap["Notice"])
	banner := cs.LiveBanner()
	common.OptionMapRWMutex.RUnlock()
	response := gin.H{"success": true, "message": "", "data": nil}
	if popup != nil {
		response["data"] = popup.state()
	}
	if banner != "" {
		response["banner"] = banner
	}
	c.JSON(http.StatusOK, response)
}

// PublishNoticePopup shows a popup once more to everyone. The body names what
// it shows, exactly one of:
//   - notice: the System Notice, which is saved with this text;
//   - announcement_id: a snapshot of the content of that saved announcement
//     (console_setting.StoredAnnouncementContent); the Notice is left as is.
//     expected_content, optional, is the content the admin confirmed: the
//     console reuses the id of a deleted announcement, so a page that is
//     behind the database would otherwise publish another announcement.
//
// It stores the popup text or source, turns the popup on and gives it a new
// revision, all in one transaction. The revision is the publish time in
// milliseconds, or one more than the highest revision this node or the
// database knows when that is larger, so revisions only grow and clock skew
// between nodes cannot hide a publish. Clients decide by equality; an open
// page ignores a revision older than the newest it has seen (from a node
// that has not synced yet).
func PublishNoticePopup(c *gin.Context) {
	var request struct {
		Notice          *string `json:"notice"`
		AnnouncementId  *int64  `json:"announcement_id"`
		ExpectedContent *string `json:"expected_content"`
	}
	if err := common.DecodeJson(c.Request.Body, &request); err != nil || (request.Notice == nil) == (request.AnnouncementId == nil) ||
		(request.AnnouncementId != nil && *request.AnnouncementId < 1) || (request.ExpectedContent != nil && request.AnnouncementId == nil) {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return
	}

	noticePopupPublishMu.Lock()
	defer noticePopupPublishMu.Unlock()

	var content string
	values := map[string]string{}
	audit := map[string]any{}
	if request.Notice != nil {
		content = *request.Notice
		values["Notice"] = content
		values[noticePopupSourceOptionKey] = ""
		values[noticePopupContentOptionKey] = ""
		values[noticePopupAnnouncementIdOptionKey] = "0"
		audit["source"] = noticePopupSourceNotice
	} else {
		// The saved list, from the database: another node may have saved it
		// a moment ago, and its stored order is what the ids refer to.
		announcements, err := model.GetStoredOptionValue(announcementsOptionKey)
		if err != nil {
			common.ApiError(c, err)
			return
		}
		content, err = console_setting.StoredAnnouncementContent(announcements, *request.AnnouncementId)
		if err != nil {
			common.ApiErrorStatus(c, http.StatusBadRequest, err)
			return
		}
		if request.ExpectedContent != nil && *request.ExpectedContent != content {
			common.ApiErrorStatus(c, http.StatusConflict, common.NewMessage("The announcement has changed since this page was loaded. Refresh the page and publish again."))
			return
		}
		values[noticePopupSourceOptionKey] = console_setting.NoticePopupSourceAnnouncement
		values[noticePopupContentOptionKey] = content
		values[noticePopupAnnouncementIdOptionKey] = strconv.FormatInt(*request.AnnouncementId, 10)
		audit["source"] = console_setting.NoticePopupSourceAnnouncement
		audit["announcement_id"] = *request.AnnouncementId
	}
	if strings.TrimSpace(content) == "" {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Notice content is required to publish a popup"))
		return
	}
	// Only publishing is capped: Save notice keeps working for a longer
	// Notice saved before this limit existed.
	if len(content) > noticePopupMaxNoticeBytes {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Notice content cannot exceed {{max}} KB", map[string]any{"max": noticePopupMaxNoticeBytes >> 10}))
		return
	}

	common.OptionMapRWMutex.RLock()
	memoryRevision := console_setting.GetConsoleSetting().NoticePopupRevision
	common.OptionMapRWMutex.RUnlock()
	stored, err := model.GetStoredOptionValue(noticePopupRevisionOptionKey)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	// A missing or unreadable row counts as never published.
	storedRevision, _ := strconv.ParseInt(stored, 10, 64)
	now := time.Now()
	revision := max(now.UnixMilli(), max(memoryRevision, storedRevision)+1)
	values[noticePopupEnabledOptionKey] = "true"
	values[noticePopupRevisionOptionKey] = strconv.FormatInt(revision, 10)
	values[noticePopupPublishedAtOptionKey] = strconv.FormatInt(now.Unix(), 10)
	if err := model.UpdateOptionsBulk(values); err != nil {
		common.ApiError(c, err)
		return
	}
	audit["revision"] = revision
	recordManageAudit(c, "notice_popup.publish", audit)

	// Best effort: images older than the retention period that no option
	// value mentions any more are deleted. The request does not fail on it.
	var referenced strings.Builder
	common.OptionMapRWMutex.RLock()
	for _, value := range common.OptionMap {
		referenced.WriteString(value)
		referenced.WriteByte('\n')
	}
	common.OptionMapRWMutex.RUnlock()
	if _, err := model.DeleteUnreferencedNoticeImages(referenced.String(), now.Add(-noticeImageRetention).Unix()); err != nil {
		common.SysError(common.LogText("failed to clean up notice images: %s", err.Error()))
	}

	common.ApiSuccess(c, gin.H{
		"revision":     revision,
		"published_at": now.Unix(),
		"version":      noticePopupVersion(content),
	})
}

// UploadNoticeImage stores an image for the System Notice or an announcement.
// The body is the raw image; its Content-Type and file name are ignored. Only
// PNG, JPEG, GIF and WebP pass (by their bytes, so SVG and HTML never do), up to
// noticeImageMaxBytes and noticeImageMaxSide / noticeImageMaxPixels, read from
// the header without decoding the pixels.
func UploadNoticeImage(c *gin.Context) {
	data, err := io.ReadAll(io.LimitReader(c.Request.Body, noticeImageMaxBytes+1))
	if err != nil || len(data) == 0 {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("The image could not be read"))
		return
	}
	if len(data) > noticeImageMaxBytes {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Image cannot exceed {{max}} MB", map[string]any{"max": noticeImageMaxBytes >> 20}))
		return
	}
	mimeType := http.DetectContentType(data)
	extension, ok := noticeImageExtensions[mimeType]
	if !ok {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Only PNG, JPEG, GIF and WebP images can be uploaded"))
		return
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || format != noticeImageFormats[mimeType] {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("The image could not be read"))
		return
	}
	if config.Width > noticeImageMaxSide || config.Height > noticeImageMaxSide || config.Width*config.Height > noticeImageMaxPixels {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Image dimensions cannot exceed {{side}} pixels per side or {{megapixels}} megapixels",
			map[string]any{"side": noticeImageMaxSide, "megapixels": noticeImageMaxPixels / 1_000_000}))
		return
	}
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])
	err = model.SaveNoticeImage(&model.NoticeImage{
		Hash:      hash,
		MimeType:  mimeType,
		Size:      len(data),
		Data:      model.LongText(base64.StdEncoding.EncodeToString(data)),
		CreatedAt: time.Now().Unix(),
	})
	if err != nil {
		common.ApiError(c, err)
		return
	}
	recordManageAudit(c, "notice_popup.image_upload", map[string]any{"sha256": hash})
	common.ApiSuccess(c, gin.H{
		"url":       "/api/notice/image/" + hash + "." + extension,
		"hash":      hash,
		"mime_type": mimeType,
		"size":      len(data),
		"width":     config.Width,
		"height":    config.Height,
	})
}

// GetNoticeImage serves an uploaded image at /api/notice/image/<sha256>.<ext>.
// The URL is the hash of public bytes, so any cache may keep it for good; a
// miss is never cached, so an image uploaded later under that name is found.
func GetNoticeImage(c *gin.Context) {
	match := noticeImageNamePattern.FindStringSubmatch(c.Param("name"))
	var blob noticeImageBlob
	err := gorm.ErrRecordNotFound
	if match != nil {
		blob, err = noticeImages.get(match[1])
	}
	if err == nil && noticeImageExtensions[blob.mimeType] != match[2] {
		err = gorm.ErrRecordNotFound
	}
	if err != nil {
		status := http.StatusNotFound
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			status = http.StatusInternalServerError
		}
		c.Header("Cache-Control", "no-store")
		c.AbortWithStatus(status)
		return
	}

	etag := `"` + match[1] + `"`
	// Replaces the private-response headers middleware.NoSharedCache set on
	// this /api response; the 404 and 500 above keep them.
	middleware.AllowSharedCache(c, "public, max-age=31536000, immutable")
	c.Header("ETag", etag)
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Security-Policy", "default-src 'none'; img-src 'self'; style-src 'unsafe-inline'; sandbox")
	c.Header("Content-Disposition", "inline")
	if common.ETagMatches(c.GetHeader("If-None-Match"), etag) {
		c.Status(http.StatusNotModified)
		return
	}
	c.Data(http.StatusOK, blob.mimeType, blob.data)
}

type noticeImageBlob struct {
	mimeType string
	data     []byte
}

// noticeImageCache keeps the images of the popup text (noticePopupText) in
// memory on this node, so first-time visitors do not each read every
// screenshot from the database. Only images that text mentions are kept,
// within noticeImageCacheMaxEntries and noticeImageCacheMaxBytes; drafts and
// previews are read from the database each time. The entries are dropped on
// the first request after that text changes, so a deleted image needs no
// eviction.
type noticeImageCache struct {
	mu      sync.Mutex
	text    string                     // the popup text the entries were filled for
	entries map[string]noticeImageBlob // hash -> image
	bytes   int
}

var noticeImages noticeImageCache

// noticeImageFlights merges concurrent database reads of one image.
var noticeImageFlights singleflight.Group

func (cache *noticeImageCache) get(hash string) (noticeImageBlob, error) {
	common.OptionMapRWMutex.RLock()
	text := noticePopupText(console_setting.GetConsoleSetting(), common.OptionMap["Notice"])
	common.OptionMapRWMutex.RUnlock()

	cache.mu.Lock()
	if cache.text != text {
		cache.text = text
		cache.entries = nil
		cache.bytes = 0
	}
	blob, ok := cache.entries[hash]
	cache.mu.Unlock()
	if ok {
		return blob, nil
	}

	loaded, err, _ := noticeImageFlights.Do(hash, func() (any, error) {
		stored, err := model.FindNoticeImage(hash)
		if err != nil {
			return nil, err
		}
		data, err := base64.StdEncoding.DecodeString(string(stored.Data))
		if err != nil {
			return nil, err
		}
		return noticeImageBlob{mimeType: stored.MimeType, data: data}, nil
	})
	if err != nil {
		return noticeImageBlob{}, err
	}
	blob = loaded.(noticeImageBlob)
	if !strings.Contains(text, hash) {
		return blob, nil
	}

	cache.mu.Lock()
	defer cache.mu.Unlock()
	_, cached := cache.entries[hash]
	if cache.text == text && !cached && len(cache.entries) < noticeImageCacheMaxEntries && cache.bytes+len(blob.data) <= noticeImageCacheMaxBytes {
		if cache.entries == nil {
			cache.entries = make(map[string]noticeImageBlob, noticeImageCacheMaxEntries)
		}
		cache.entries[hash] = blob
		cache.bytes += len(blob.data)
	}
	return blob, nil
}

// AcknowledgeNoticePopup records that the signed-in user closed the popup of
// the given revision, so their other devices do not show it again. A revision
// that is not the current one is not recorded (recorded: false): the tab that
// sent it is stale, and the newer popup must still show.
func AcknowledgeNoticePopup(c *gin.Context) {
	var request struct {
		Revision int64 `json:"revision"`
	}
	if err := common.DecodeJson(c.Request.Body, &request); err != nil || request.Revision <= 0 {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return
	}
	common.OptionMapRWMutex.RLock()
	liveRevision := console_setting.GetConsoleSetting().NoticePopupRevision
	common.OptionMapRWMutex.RUnlock()
	if liveRevision != request.Revision {
		// Another node may have published a moment ago and this one has not
		// synced its options yet.
		stored, err := model.GetStoredOptionValue(noticePopupRevisionOptionKey)
		if err != nil {
			common.ApiErrorT(c, "Update failed")
			return
		}
		if storedRevision, _ := strconv.ParseInt(stored, 10, 64); storedRevision != request.Revision {
			common.ApiSuccess(c, gin.H{"recorded": false})
			return
		}
	}
	if err := model.RecordNoticePopupAck(c.GetInt("id"), request.Revision, time.Now().Unix()); err != nil {
		common.ApiErrorT(c, "Update failed")
		return
	}
	common.ApiSuccess(c, gin.H{"recorded": true})
}
