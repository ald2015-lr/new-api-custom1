package controller

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/console_setting"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// noticePopupRootID is the root operator of the notice popup tests; any other
// id is an ordinary signed-in user, and 0 a visitor.
const noticePopupRootID = 1

// noticeWebPFixture is a 1x1 lossless WebP that http.DetectContentType sniffs
// as image/webp.
const noticeWebPFixture = "UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA=="

type noticePopupEnvelope[T any] struct {
	Success       bool           `json:"success"`
	Message       string         `json:"message"`
	MessageKey    string         `json:"message_key"`
	MessageParams map[string]any `json:"message_params"`
	Data          T              `json:"data"`
}

type noticePopupPublished struct {
	Revision    int64  `json:"revision"`
	PublishedAt int64  `json:"published_at"`
	Version     string `json:"version"`
}

type noticeImageUploaded struct {
	URL      string `json:"url"`
	Hash     string `json:"hash"`
	MimeType string `json:"mime_type"`
	Size     int    `json:"size"`
	Width    int    `json:"width"`
	Height   int    `json:"height"`
}

// setupNoticePopupTest runs on the default SQLite database of
// setupManageUserTestDB, with an empty option map and the popup never
// published; both are put back afterwards.
func setupNoticePopupTest(t *testing.T) *gorm.DB {
	t.Helper()
	db := setupManageUserTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.Option{}, &model.NoticeImage{}, &model.NoticePopupAck{}, &model.SystemTask{}))
	previousOptions := common.OptionMap
	previousConsole := *console_setting.GetConsoleSetting()
	t.Cleanup(func() {
		common.OptionMap = previousOptions
		*console_setting.GetConsoleSetting() = previousConsole
	})
	common.OptionMap = map[string]string{}
	cs := console_setting.GetConsoleSetting()
	cs.NoticePopupEnabled, cs.NoticePopupRevision, cs.NoticePopupPublishedAt = false, 0, 0
	return db
}

// noticePopupRequest serves one request through the notice popup routes as
// the router mounts them, as userID (root for noticePopupRootID, a visitor for
// 0). headers are name/value pairs.
func noticePopupRequest(t *testing.T, userID int, method, target string, body []byte, headers ...string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		if userID == 0 {
			return
		}
		c.Set("id", userID)
		c.Set("role", common.RoleCommonUser)
		if userID == noticePopupRootID {
			c.Set("role", common.RoleRootUser)
			c.Set("username", "root-operator")
		}
	})
	router.GET("/api/status", GetStatus)
	router.GET("/api/notice/popup", GetNoticePopup)
	router.GET("/api/notice/image/:name", GetNoticeImage)
	router.GET("/api/user/self", GetSelf)
	router.POST("/api/user/notice_popup/ack", AcknowledgeNoticePopup)
	router.PUT("/api/option/", UpdateOption)
	router.POST("/api/option/notice/popup", PublishNoticePopup)
	router.POST("/api/option/notice/image", UploadNoticeImage)
	request := httptest.NewRequest(method, target, bytes.NewReader(body))
	for i := 0; i+1 < len(headers); i += 2 {
		request.Header.Set(headers[i], headers[i+1])
	}
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

func decodeNoticePopup[T any](t *testing.T, recorder *httptest.ResponseRecorder) noticePopupEnvelope[T] {
	t.Helper()
	var envelope noticePopupEnvelope[T]
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &envelope), recorder.Body.String())
	return envelope
}

func publishNoticePopup(t *testing.T, notice string) noticePopupPublished {
	t.Helper()
	body, err := common.Marshal(map[string]string{"notice": notice})
	require.NoError(t, err)
	recorder := noticePopupRequest(t, noticePopupRootID, http.MethodPost, "/api/option/notice/popup", body)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	response := decodeNoticePopup[noticePopupPublished](t, recorder)
	require.True(t, response.Success, recorder.Body.String())
	return response.Data
}

func acknowledgeNoticePopup(t *testing.T, userID int, revision int64) (recorded bool) {
	t.Helper()
	recorder := noticePopupRequest(t, userID, http.MethodPost, "/api/user/notice_popup/ack", fmt.Appendf(nil, `{"revision":%d}`, revision))
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	response := decodeNoticePopup[struct {
		Recorded bool `json:"recorded"`
	}](t, recorder)
	require.True(t, response.Success, recorder.Body.String())
	return response.Data.Recorded
}

func storedNoticeOptions(t *testing.T, db *gorm.DB) map[string]string {
	t.Helper()
	var options []model.Option
	require.NoError(t, db.Find(&options).Error)
	values := make(map[string]string, len(options))
	for _, option := range options {
		values[option.Key] = option.Value
	}
	return values
}

func noticeImageFixture(t *testing.T, format string, width, height int) []byte {
	t.Helper()
	picture := image.NewGray(image.Rect(0, 0, width, height))
	var buffer bytes.Buffer
	switch format {
	case "png":
		require.NoError(t, png.Encode(&buffer, picture))
	case "jpeg":
		require.NoError(t, jpeg.Encode(&buffer, picture, nil))
	case "gif":
		require.NoError(t, gif.Encode(&buffer, picture, nil))
	default:
		require.FailNow(t, "unknown fixture format "+format)
	}
	return buffer.Bytes()
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestPublishNoticePopup(t *testing.T) {
	db := setupNoticePopupTest(t)
	notice := "## Gemini Helium 正式上线\n\n![bench](/api/notice/image/x.png)"

	t.Run("publishes notice and enables popup", func(t *testing.T) {
		published := publishNoticePopup(t, notice)
		assert.Positive(t, published.Revision)
		assert.InDelta(t, time.Now().Unix(), published.PublishedAt, 5)
		assert.Equal(t, noticePopupVersion(notice), published.Version)
		cs := console_setting.GetConsoleSetting()
		assert.Equal(t, notice, common.OptionMap["Notice"])
		assert.True(t, cs.NoticePopupEnabled)
		assert.Equal(t, published.Revision, cs.NoticePopupRevision)
		assert.Equal(t, published.PublishedAt, cs.NoticePopupPublishedAt)
		assert.Equal(t, map[string]string{
			"Notice":                        notice,
			noticePopupEnabledOptionKey:     "true",
			noticePopupRevisionOptionKey:    strconv.FormatInt(published.Revision, 10),
			noticePopupPublishedAtOptionKey: strconv.FormatInt(published.PublishedAt, 10),
		}, storedNoticeOptions(t, db))

		// One specific row replaces the generic option.update rows.
		var audits []model.AuditLog
		require.NoError(t, model.LOG_DB.Order("id").Find(&audits).Error)
		require.Len(t, audits, 1)
		assert.Equal(t, "notice_popup.publish", audits[0].Action)
		assert.Equal(t, noticePopupRootID, audits[0].UserId)
		require.NotNil(t, audits[0].Other.Op)
		params, err := common.Marshal(audits[0].Other.Op.Params)
		require.NoError(t, err)
		assert.JSONEq(t, fmt.Sprintf(`{"revision":%d}`, published.Revision), string(params))
	})

	t.Run("revision stays distinct after a skewed stored revision", func(t *testing.T) {
		preset := time.Now().UnixMilli() + 1_000_000_000
		require.NoError(t, model.UpdateOptionsBulk(map[string]string{noticePopupRevisionOptionKey: strconv.FormatInt(preset, 10)}))
		assert.Equal(t, preset+1, publishNoticePopup(t, notice).Revision)
	})

	before := storedNoticeOptions(t, db)
	for _, tc := range []struct {
		name, body, messageKey string
		params                 map[string]any
	}{
		{"blank notice is refused", `{"notice":"  \n\t "}`, "Notice content is required to publish a popup", nil},
		{"notice over 128 KiB is refused", `{"notice":"` + strings.Repeat("a", 128*1024+1) + `"}`, "Notice content cannot exceed {{max}} KB", map[string]any{"max": float64(128)}},
		{"malformed body", `{"notice":`, "Invalid parameters", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := noticePopupRequest(t, noticePopupRootID, http.MethodPost, "/api/option/notice/popup", []byte(tc.body))
			assert.Equal(t, http.StatusBadRequest, recorder.Code)
			response := decodeNoticePopup[any](t, recorder)
			assert.False(t, response.Success)
			assert.Equal(t, tc.messageKey, response.MessageKey)
			assert.Equal(t, tc.params, response.MessageParams)
			assert.Equal(t, before, storedNoticeOptions(t, db), "nothing changes")
		})
	}
}

func TestUpdateOptionRefusesNoticePopupRevisionKeys(t *testing.T) {
	db := setupNoticePopupTest(t)
	published := publishNoticePopup(t, "notice")

	for _, key := range []string{noticePopupRevisionOptionKey, noticePopupPublishedAtOptionKey} {
		t.Run(key, func(t *testing.T) {
			before := storedNoticeOptions(t, db)[key]
			recorder := noticePopupRequest(t, noticePopupRootID, http.MethodPut, "/api/option/", fmt.Appendf(nil, `{"key":%q,"value":"1"}`, key))
			response := decodeNoticePopup[any](t, recorder)
			assert.False(t, response.Success)
			assert.Equal(t, "The popup revision is set by publishing the notice", response.MessageKey)
			assert.Equal(t, before, storedNoticeOptions(t, db)[key])
		})
	}
	assert.Equal(t, published.Revision, console_setting.GetConsoleSetting().NoticePopupRevision)
	assert.Equal(t, published.PublishedAt, console_setting.GetConsoleSetting().NoticePopupPublishedAt)

	t.Run("the switch stays writable", func(t *testing.T) {
		recorder := noticePopupRequest(t, noticePopupRootID, http.MethodPut, "/api/option/", []byte(`{"key":"console_setting.notice_popup_enabled","value":false}`))
		assert.True(t, decodeNoticePopup[any](t, recorder).Success, recorder.Body.String())
		assert.False(t, console_setting.GetConsoleSetting().NoticePopupEnabled)
		assert.Equal(t, "false", storedNoticeOptions(t, db)[noticePopupEnabledOptionKey])
	})
}

func TestGetStatusNoticePopupDescriptor(t *testing.T) {
	setupNoticePopupTest(t)
	cs := console_setting.GetConsoleSetting()
	for _, tc := range []struct {
		name     string
		enabled  bool
		revision int64
		notice   string
		live     bool
	}{
		{"live", true, 1797616147000, "## notice", true},
		{"switched off", false, 1797616147000, "## notice", false},
		{"never published", true, 0, "## notice", false},
		{"blank notice", true, 1797616147000, " \n\t", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cs.NoticePopupEnabled, cs.NoticePopupRevision, cs.NoticePopupPublishedAt = tc.enabled, tc.revision, 1797616147
			common.OptionMap["Notice"] = tc.notice
			status := decodeNoticePopup[map[string]any](t, noticePopupRequest(t, 0, http.MethodGet, "/api/status", nil))
			require.True(t, status.Success)
			content := decodeNoticePopup[*noticePopupContent](t, noticePopupRequest(t, 0, http.MethodGet, "/api/notice/popup", nil))
			if !tc.live {
				assert.NotContains(t, status.Data, "notice_popup")
				assert.Nil(t, content.Data)
				return
			}
			require.NotNil(t, content.Data)
			assert.Equal(t, map[string]any{
				"revision":     float64(tc.revision),
				"published_at": float64(1797616147),
				"version":      content.Data.Version,
			}, status.Data["notice_popup"])
			assert.Len(t, content.Data.Version, 16)
		})
	}
}

func TestGetNoticePopupContent(t *testing.T) {
	setupNoticePopupTest(t)
	notice := "## Gemini Helium 正式上线"
	published := publishNoticePopup(t, notice)

	recorder := noticePopupRequest(t, 0, http.MethodGet, "/api/notice/popup?r=1&v=x", nil)
	require.Equal(t, http.StatusOK, recorder.Code)
	response := decodeNoticePopup[noticePopupContent](t, recorder)
	require.True(t, response.Success)
	assert.Equal(t, noticePopupContent{Revision: published.Revision, PublishedAt: published.PublishedAt, Version: published.Version, Content: notice}, response.Data)
	assert.Equal(t, "no-cache", recorder.Header().Get("Cache-Control"))
	assert.Equal(t, "Accept-Encoding", recorder.Header().Get("Vary"))
	etag := recorder.Header().Get("ETag")
	assert.True(t, strings.HasPrefix(etag, `W/"`), etag)

	t.Run("matching If-None-Match", func(t *testing.T) {
		recorder := noticePopupRequest(t, 0, http.MethodGet, "/api/notice/popup", nil, "If-None-Match", etag)
		assert.Equal(t, http.StatusNotModified, recorder.Code)
		assert.Empty(t, recorder.Body.String())
	})

	t.Run("silent edit changes version not revision", func(t *testing.T) {
		require.NoError(t, model.UpdateOption("Notice", notice+" (typo fixed)"))
		recorder := noticePopupRequest(t, 0, http.MethodGet, "/api/notice/popup", nil, "If-None-Match", etag)
		require.Equal(t, http.StatusOK, recorder.Code)
		edited := decodeNoticePopup[noticePopupContent](t, recorder).Data
		assert.Equal(t, published.Revision, edited.Revision)
		assert.NotEqual(t, published.Version, edited.Version)
		assert.NotEqual(t, etag, recorder.Header().Get("ETag"))
	})

	t.Run("not live", func(t *testing.T) {
		require.NoError(t, model.UpdateOption(noticePopupEnabledOptionKey, "false"))
		recorder := noticePopupRequest(t, 0, http.MethodGet, "/api/notice/popup", nil)
		require.Equal(t, http.StatusOK, recorder.Code)
		assert.JSONEq(t, `{"success":true,"message":"","data":null}`, recorder.Body.String())
	})
}

func TestAcknowledgeNoticePopup(t *testing.T) {
	db := setupNoticePopupTest(t)
	const userID = 7
	revision := publishNoticePopup(t, "notice").Revision
	storedAck := func() model.NoticePopupAck {
		var ack model.NoticePopupAck
		require.NoError(t, db.Take(&ack, "user_id = ?", userID).Error)
		return ack
	}

	t.Run("records the live revision", func(t *testing.T) {
		assert.True(t, acknowledgeNoticePopup(t, userID, revision))
		seen, err := model.GetNoticePopupSeenRevision(userID)
		require.NoError(t, err)
		assert.Equal(t, revision, seen)
		assert.InDelta(t, time.Now().Unix(), storedAck().AcknowledgedAt, 5)
	})

	t.Run("repeat is idempotent", func(t *testing.T) {
		require.NoError(t, db.Model(&model.NoticePopupAck{}).Where("user_id = ?", userID).Update("acknowledged_at", 1000).Error)
		assert.True(t, acknowledgeNoticePopup(t, userID, revision))
		assert.Equal(t, model.NoticePopupAck{UserId: userID, Revision: revision, AcknowledgedAt: 1000}, storedAck())
	})

	t.Run("stale revision is not recorded", func(t *testing.T) {
		assert.False(t, acknowledgeNoticePopup(t, userID, revision-1))
		assert.Equal(t, revision, storedAck().Revision)
	})

	t.Run("accepts a revision another node published", func(t *testing.T) {
		const otherUserID = 8
		newer := revision + 5
		// The database holds the newer revision; this node has not synced it.
		require.NoError(t, db.Save(&model.Option{Key: noticePopupRevisionOptionKey, Value: strconv.FormatInt(newer, 10)}).Error)
		assert.Equal(t, revision, console_setting.GetConsoleSetting().NoticePopupRevision)
		assert.True(t, acknowledgeNoticePopup(t, otherUserID, newer))
		seen, err := model.GetNoticePopupSeenRevision(otherUserID)
		require.NoError(t, err)
		assert.Equal(t, newer, seen)
		require.NoError(t, db.Save(&model.Option{Key: noticePopupRevisionOptionKey, Value: strconv.FormatInt(revision, 10)}).Error)
	})

	t.Run("non-positive revision", func(t *testing.T) {
		for _, body := range []string{`{"revision":0}`, `{"revision":-1}`, `{"revision":`} {
			recorder := noticePopupRequest(t, userID, http.MethodPost, "/api/user/notice_popup/ack", []byte(body))
			assert.Equal(t, http.StatusBadRequest, recorder.Code, body)
			assert.Equal(t, "Invalid parameters", decodeNoticePopup[any](t, recorder).MessageKey, body)
		}
	})

	t.Run("new publish overwrites the row", func(t *testing.T) {
		next := publishNoticePopup(t, "next notice").Revision
		require.NotEqual(t, revision, next)
		assert.True(t, acknowledgeNoticePopup(t, userID, next))
		var acks []model.NoticePopupAck
		require.NoError(t, db.Where("user_id = ?", userID).Find(&acks).Error)
		require.Len(t, acks, 1)
		assert.Equal(t, next, acks[0].Revision)
	})
}

func TestSelfUserDataCarriesNoticePopupSeenRevision(t *testing.T) {
	db := setupNoticePopupTest(t)
	for _, id := range []int{7, 8} {
		name := fmt.Sprintf("notice-user-%d", id)
		require.NoError(t, db.Create(&model.User{Id: id, Username: name, Password: "password", Role: common.RoleCommonUser,
			Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1, AffCode: name}).Error)
	}
	revision := publishNoticePopup(t, "notice").Revision
	require.True(t, acknowledgeNoticePopup(t, 7, revision))

	for id, want := range map[int]float64{7: float64(revision), 8: 0} {
		self := decodeNoticePopup[map[string]any](t, noticePopupRequest(t, id, http.MethodGet, "/api/user/self", nil))
		require.True(t, self.Success)
		assert.Equal(t, want, self.Data["notice_popup_seen_revision"], "user %d", id)
	}
}

func TestUploadNoticeImage(t *testing.T) {
	db := setupNoticePopupTest(t)
	webp, err := base64.StdEncoding.DecodeString(noticeWebPFixture)
	require.NoError(t, err)
	pngSignature := []byte("\x89PNG\r\n\x1a\n")

	for _, tc := range []struct {
		name      string
		body      []byte
		mimeType  string
		extension string
		width     int
		height    int
	}{
		{"png", noticeImageFixture(t, "png", 3, 2), "image/png", "png", 3, 2},
		{"jpeg", noticeImageFixture(t, "jpeg", 4, 5), "image/jpeg", "jpg", 4, 5},
		{"gif", noticeImageFixture(t, "gif", 6, 7), "image/gif", "gif", 6, 7},
		{"webp", webp, "image/webp", "webp", 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := noticePopupRequest(t, noticePopupRootID, http.MethodPost, "/api/option/notice/image", tc.body, "Content-Type", "application/octet-stream")
			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			response := decodeNoticePopup[noticeImageUploaded](t, recorder)
			require.True(t, response.Success, recorder.Body.String())
			hash := sha256Hex(tc.body)
			assert.Equal(t, noticeImageUploaded{
				URL: "/api/notice/image/" + hash + "." + tc.extension, Hash: hash, MimeType: tc.mimeType,
				Size: len(tc.body), Width: tc.width, Height: tc.height,
			}, response.Data)
			stored, err := model.FindNoticeImage(hash)
			require.NoError(t, err)
			assert.Equal(t, base64.StdEncoding.EncodeToString(tc.body), string(stored.Data))
			assert.Equal(t, tc.mimeType, stored.MimeType)
		})
	}

	var audit model.AuditLog
	require.NoError(t, model.LOG_DB.Where("action = ?", "notice_popup.image_upload").Order("id").First(&audit).Error)
	require.NotNil(t, audit.Other.Op)
	params, err := common.Marshal(audit.Other.Op.Params)
	require.NoError(t, err)
	assert.JSONEq(t, fmt.Sprintf(`{"sha256":%q}`, sha256Hex(noticeImageFixture(t, "png", 3, 2))), string(params))

	dimensions := map[string]any{"side": float64(8192), "megapixels": float64(25)}
	for _, tc := range []struct {
		name, messageKey string
		body             []byte
		params           map[string]any
	}{
		{"svg", "Only PNG, JPEG, GIF and WebP images can be uploaded", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`), nil},
		{"html", "Only PNG, JPEG, GIF and WebP images can be uploaded", []byte(`<!DOCTYPE html><html><body>hi</body></html>`), nil},
		{"png signature with garbage", "The image could not be read", append(append([]byte{}, pngSignature...), bytes.Repeat([]byte{0x42}, 64)...), nil},
		{"empty body", "The image could not be read", nil, nil},
		{"over 2 MiB", "Image cannot exceed {{max}} MB", bytes.Repeat([]byte{0}, 2<<20+1), map[string]any{"max": float64(2)}},
		{"side over 8192 pixels", "Image dimensions cannot exceed {{side}} pixels per side or {{megapixels}} megapixels", noticeImageFixture(t, "png", 9000, 1), dimensions},
		{"over 25 megapixels", "Image dimensions cannot exceed {{side}} pixels per side or {{megapixels}} megapixels", noticeImageFixture(t, "png", 5000, 5001), dimensions},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var before int64
			require.NoError(t, db.Model(&model.NoticeImage{}).Count(&before).Error)
			recorder := noticePopupRequest(t, noticePopupRootID, http.MethodPost, "/api/option/notice/image", tc.body, "Content-Type", "image/png")
			assert.Equal(t, http.StatusBadRequest, recorder.Code)
			response := decodeNoticePopup[any](t, recorder)
			assert.False(t, response.Success)
			assert.Equal(t, tc.messageKey, response.MessageKey)
			assert.Equal(t, tc.params, response.MessageParams)
			var after int64
			require.NoError(t, db.Model(&model.NoticeImage{}).Count(&after).Error)
			assert.Equal(t, before, after, "nothing is stored")
		})
	}

	t.Run("same bytes twice", func(t *testing.T) {
		body := noticeImageFixture(t, "png", 3, 2)
		hash := sha256Hex(body)
		require.NoError(t, db.Model(&model.NoticeImage{}).Where("hash = ?", hash).Update("created_at", 1000).Error)
		recorder := noticePopupRequest(t, noticePopupRootID, http.MethodPost, "/api/option/notice/image", body)
		require.True(t, decodeNoticePopup[noticeImageUploaded](t, recorder).Success, recorder.Body.String())
		var rows []model.NoticeImage
		require.NoError(t, db.Where("hash = ?", hash).Find(&rows).Error)
		require.Len(t, rows, 1)
		assert.InDelta(t, time.Now().Unix(), rows[0].CreatedAt, 5)
	})
}

func TestGetNoticeImage(t *testing.T) {
	setupNoticePopupTest(t)
	body := noticeImageFixture(t, "png", 3, 2)
	upload := decodeNoticePopup[noticeImageUploaded](t, noticePopupRequest(t, noticePopupRootID, http.MethodPost, "/api/option/notice/image", body))
	require.True(t, upload.Success)

	t.Run("serves with immutable headers", func(t *testing.T) {
		recorder := noticePopupRequest(t, 0, http.MethodGet, upload.Data.URL, nil)
		require.Equal(t, http.StatusOK, recorder.Code)
		assert.Equal(t, body, recorder.Body.Bytes())
		assert.Equal(t, "image/png", recorder.Header().Get("Content-Type"))
		assert.Equal(t, "public, max-age=31536000, immutable", recorder.Header().Get("Cache-Control"))
		assert.Equal(t, `"`+upload.Data.Hash+`"`, recorder.Header().Get("ETag"))
		assert.Equal(t, "nosniff", recorder.Header().Get("X-Content-Type-Options"))
		assert.Equal(t, "default-src 'none'; img-src 'self'; style-src 'unsafe-inline'; sandbox", recorder.Header().Get("Content-Security-Policy"))
		assert.Empty(t, recorder.Header().Get("Cross-Origin-Resource-Policy"))
	})

	t.Run("served again from the node cache once the Notice uses it", func(t *testing.T) {
		require.NoError(t, model.UpdateOption("Notice", "![x]("+upload.Data.URL+")"))
		require.Equal(t, http.StatusOK, noticePopupRequest(t, 0, http.MethodGet, upload.Data.URL, nil).Code)
		require.NoError(t, model.DB.Where("hash = ?", upload.Data.Hash).Delete(&model.NoticeImage{}).Error)
		recorder := noticePopupRequest(t, 0, http.MethodGet, upload.Data.URL, nil)
		assert.Equal(t, http.StatusOK, recorder.Code)
		assert.Equal(t, body, recorder.Body.Bytes())

		// A changed Notice drops the entries, so the deleted image is gone.
		require.NoError(t, model.UpdateOption("Notice", "no images"))
		assert.Equal(t, http.StatusNotFound, noticePopupRequest(t, 0, http.MethodGet, upload.Data.URL, nil).Code)
		require.NoError(t, model.SaveNoticeImage(&model.NoticeImage{Hash: upload.Data.Hash, MimeType: "image/png", Size: len(body),
			Data: model.LongText(base64.StdEncoding.EncodeToString(body)), CreatedAt: time.Now().Unix()}))
	})

	t.Run("If-None-Match", func(t *testing.T) {
		recorder := noticePopupRequest(t, 0, http.MethodGet, upload.Data.URL, nil, "If-None-Match", `"`+upload.Data.Hash+`"`)
		assert.Equal(t, http.StatusNotModified, recorder.Code)
		assert.Empty(t, recorder.Body.Bytes())
	})

	for _, name := range []string{
		upload.Data.Hash + ".jpg",
		strings.Repeat("0", 64) + ".png",
		"abc.png",
		strings.ToUpper(upload.Data.Hash) + ".png",
	} {
		t.Run("not found "+name, func(t *testing.T) {
			recorder := noticePopupRequest(t, 0, http.MethodGet, "/api/notice/image/"+name, nil)
			assert.Equal(t, http.StatusNotFound, recorder.Code)
			assert.Equal(t, "no-store", recorder.Header().Get("Cache-Control"))
			assert.Empty(t, recorder.Header().Get("ETag"))
		})
	}
}

func TestPublishNoticePopupCleansUnreferencedImages(t *testing.T) {
	t.Run("deletes only old unreferenced images", func(t *testing.T) {
		db := setupNoticePopupTest(t)
		now := time.Now()
		old := now.Add(-31 * 24 * time.Hour).Unix()
		images := map[string]int64{
			strings.Repeat("a", 64): old,                                  // old and unreferenced: deleted
			strings.Repeat("b", 64): old,                                  // old, referenced from About: kept
			strings.Repeat("c", 64): now.Add(-29 * 24 * time.Hour).Unix(), // young and unreferenced: kept
		}
		for hash, createdAt := range images {
			require.NoError(t, model.SaveNoticeImage(&model.NoticeImage{Hash: hash, MimeType: "image/png", Size: 1, Data: "AA==", CreatedAt: createdAt}))
		}
		common.OptionMap["About"] = "<img src=\"/api/notice/image/" + strings.Repeat("b", 64) + ".png\">"

		publishNoticePopup(t, "notice without images")

		var remaining []string
		require.NoError(t, db.Model(&model.NoticeImage{}).Order("hash").Pluck("hash", &remaining).Error)
		assert.Equal(t, []string{strings.Repeat("b", 64), strings.Repeat("c", 64)}, remaining)
	})

	t.Run("keeps an image uploaded again while the cleanup runs", func(t *testing.T) {
		db := setupNoticePopupTest(t)
		body := noticeImageFixture(t, "png", 3, 2)
		hash := sha256Hex(body)
		recorder := noticePopupRequest(t, noticePopupRootID, http.MethodPost, "/api/option/notice/image", body)
		require.True(t, decodeNoticePopup[noticeImageUploaded](t, recorder).Success, recorder.Body.String())
		require.NoError(t, db.Model(&model.NoticeImage{}).Where("hash = ?", hash).Update("created_at", time.Now().Add(-40*24*time.Hour).Unix()).Error)

		// Another tab or node uploads the same bytes right after the cleanup
		// has read the old hashes and before it deletes them.
		var reuploaded noticePopupEnvelope[noticeImageUploaded]
		var intercepted atomic.Bool
		require.NoError(t, db.Callback().Query().After("gorm:query").Register("notice_image_reupload_race", func(tx *gorm.DB) {
			if tx.Statement.Table == "notice_images" && intercepted.CompareAndSwap(false, true) {
				recorder := noticePopupRequest(t, noticePopupRootID, http.MethodPost, "/api/option/notice/image", body)
				reuploaded = decodeNoticePopup[noticeImageUploaded](t, recorder)
			}
		}))
		t.Cleanup(func() { assert.NoError(t, db.Callback().Query().Remove("notice_image_reupload_race")) })

		publishNoticePopup(t, "notice without images")

		require.True(t, intercepted.Load(), "the cleanup read the old hashes")
		require.True(t, reuploaded.Success)
		served := noticePopupRequest(t, 0, http.MethodGet, reuploaded.Data.URL, nil)
		assert.Equal(t, http.StatusOK, served.Code, "the URL the upload returned still serves the image")
		assert.Equal(t, body, served.Body.Bytes())
	})
}
