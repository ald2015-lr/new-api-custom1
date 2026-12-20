package router

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/controller"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	pluginruntime "github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/plugins"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/QuantumNous/new-api/setting/console_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// publicRevalidatedPaths serve public content that shared caches may keep
// and revalidate (controller.serveRevalidatedJSON and serveRevalidatedData);
// every other /api response is private to its requester.
var publicRevalidatedPaths = []string{"/api/notice", "/api/about", "/api/user-agreement", "/api/privacy-policy", "/api/home_page_content", "/api/notice/popup"}

// disableGlobalAPIRateLimit keeps the hundreds of requests of a route walk
// under the global API limit; set it before the engine is built.
func disableGlobalAPIRateLimit(t *testing.T) {
	t.Helper()
	previous := common.GlobalApiRateLimitEnable
	common.GlobalApiRateLimitEnable = false
	t.Cleanup(func() { common.GlobalApiRateLimitEnable = previous })
}

// cacheHeaderRequest sends method path with the given request headers.
func cacheHeaderRequest(engine http.Handler, method, path string, header map[string]string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, nil)
	for name, value := range header {
		request.Header.Set(name, value)
	}
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, request)
	return response
}

// assertNoSharedCache checks the headers that keep a response out of every
// shared cache, including caches that ignore Cache-Control (BaoTa).
func assertNoSharedCache(t *testing.T, response *httptest.ResponseRecorder, name string) {
	t.Helper()
	header := response.Header()
	assert.Contains(t, header.Get("Cache-Control"), "no-store", name)
	assert.Equal(t, []string{"*"}, header.Values("Vary"), name)
	assert.Equal(t, "0", header.Get("X-Accel-Expires"), name)
	assert.Equal(t, "no-store", header.Get("CDN-Cache-Control"), name)
	assert.Equal(t, "no-store", header.Get("Surrogate-Control"), name)
}

// Every per-user or authenticated GET answers with headers that stop shared
// caches whatever its status (here anonymous: mostly 401), and an anonymous
// answer never names a user.
func TestPerUserResponsesForbidSharedCaches(t *testing.T) {
	setupRouterAuthzTest(t)
	disableGlobalAPIRateLimit(t)
	engine := newAccessTokenScopeTestEngine(t, gin.RecoveryWithWriter(io.Discard))

	type probe struct{ method, path string }
	var probes []probe
	for _, route := range engine.Routes() {
		dashboard := strings.HasPrefix(route.Path, "/api/") || strings.HasPrefix(route.Path, "/dashboard/") || strings.HasPrefix(route.Path, "/v1/dashboard/")
		if route.Method != http.MethodGet || !dashboard || slices.Contains(publicRevalidatedPaths, route.Path) ||
			strings.HasPrefix(route.Path, "/api/fingerprints/log/") {
			continue
		}
		probes = append(probes, probe{route.Method, route.Path})
	}
	// Relay reads answered per API key. The WebSocket upgrades GET
	// /v1/responses and GET /v1/realtime are not cacheable and stay out.
	for _, path := range []string{
		"/v1/models", "/v1/models/:model", "/v1beta/models", "/v1beta/openai/models",
		relayconstant.NovelAIUserSubscriptionPath, relayconstant.NovelAIUserDataPath,
		"/v1" + relayconstant.NovelAIUserSubscriptionPath, "/v1" + relayconstant.NovelAIUserDataPath,
		"/mj/task/:id/fetch", "/mj/task/:id/image-seed", "/:mode/mj/task/:id/fetch", "/:mode/mj/task/:id/image-seed",
		"/v1/video/generations/:task_id",
		"/v1/tasks/:key", "/v1/tasks/:key/artifacts", "/v1/tasks/:key/artifacts/:artifact_key/content",
	} {
		probes = append(probes, probe{http.MethodGet, path})
	}
	probes = append(probes, probe{http.MethodHead, "/v1/tasks/:key/artifacts/:artifact_key/content"})
	for _, protocol := range pluginruntime.HostProtocols() {
		for _, operation := range protocol.Operations {
			for _, method := range operation.Methods {
				if method == http.MethodGet || method == http.MethodHead {
					probes = append(probes, probe{method, operation.Path})
				}
			}
		}
	}
	// The built-in plugins' query routes (GET /suno/fetch/:task_id,
	// /api/v1/tasks/:task_id and the rest, with their /{key} copies) reach the
	// production plugin pipeline through NoRoute, outside every host group.
	registry := pluginruntime.NewRegistry()
	for _, plugin := range pluginruntime.DefaultRegistry.Generation().Plugins() {
		source, err := plugins.Source(plugin.Meta.Key)
		require.NoError(t, err)
		_, err = registry.RegisterFactory(source, pluginruntime.Options{Key: plugin.Meta.Key})
		require.NoError(t, err)
	}
	require.NoError(t, registry.SetGenerationPreparer(newPluginGenerationBuilder(engine.Routes(), nil, productionPluginRouteHandlers).prepare))
	require.Empty(t, registry.RoutingErrors())
	engine.NoRoute((&pluginRouteDispatcher{registry: registry}).dispatch, controller.RelayNotFound)
	pluginReads := 0
	for _, group := range registry.Generation().RouteGroups() {
		if group.Method == http.MethodGet || group.Method == http.MethodHead {
			probes = append(probes, probe{group.Method, group.GinPath})
			pluginReads++
		}
	}
	require.Greater(t, pluginReads, 10)
	require.Greater(t, len(probes), 100)

	for _, probe := range probes {
		segments := strings.Split(probe.path, "/")
		for i, segment := range segments {
			switch {
			case strings.HasPrefix(segment, ":"):
				segments[i] = "1"
			case strings.HasPrefix(segment, "*"):
				segments[i] = "x"
			}
		}
		name := probe.method + " " + probe.path
		response := cacheHeaderRequest(engine, probe.method, strings.Join(segments, "/"), map[string]string{"Accept-Encoding": "gzip"})
		assertNoSharedCache(t, response, name)
		assert.Empty(t, response.Header().Values(middleware.AuthUserIDHeader), name)
	}

	// gzip writes "Vary: Accept-Encoding" before the handlers run;
	// NoSharedCache comes after it and replaces the value.
	status := cacheHeaderRequest(engine, http.MethodGet, "/api/status", map[string]string{"Accept-Encoding": "gzip"})
	assert.Equal(t, "gzip", status.Header().Get("Content-Encoding"))
	assert.Equal(t, []string{"*"}, status.Header().Values("Vary"))
}

// The public content pages keep their revalidated cache policy: an ETag,
// no-cache and one representation per encoding, never the private headers.
func TestPublicRevalidatedContentKeepsItsCachePolicy(t *testing.T) {
	setupRouterAuthzTest(t)
	disableGlobalAPIRateLimit(t)
	// No popup is live: /api/notice/popup still answers 200 (data null) with an ETag.
	consoleSetting := console_setting.GetConsoleSetting()
	previousConsole := *consoleSetting
	t.Cleanup(func() { *consoleSetting = previousConsole })
	consoleSetting.NoticePopupEnabled, consoleSetting.NoticePopupRevision = false, 0
	engine := newAccessTokenScopeTestEngine(t)

	for _, path := range publicRevalidatedPaths {
		first := cacheHeaderRequest(engine, http.MethodGet, path, map[string]string{"Accept-Encoding": "gzip"})
		require.Equal(t, http.StatusOK, first.Code, path)
		etag := first.Header().Get("ETag")
		assert.True(t, strings.HasPrefix(etag, `W/"`), "%s ETag %q", path, etag)
		revalidated := cacheHeaderRequest(engine, http.MethodGet, path, map[string]string{"Accept-Encoding": "gzip", "If-None-Match": etag})
		assert.Equal(t, http.StatusNotModified, revalidated.Code, path)
		assert.Equal(t, etag, revalidated.Header().Get("ETag"), path)
		for _, response := range []*httptest.ResponseRecorder{first, revalidated} {
			assert.Equal(t, "no-cache", response.Header().Get("Cache-Control"), path)
			assert.Equal(t, []string{"Accept-Encoding"}, response.Header().Values("Vary"), path)
			for _, name := range []string{"Pragma", "Expires", "X-Accel-Expires", "CDN-Cache-Control", "Surrogate-Control"} {
				assert.Empty(t, response.Header().Values(name), "%s %s", path, name)
			}
		}
	}
}

// A stored notice image is public and its URL is the hash of its bytes, so
// shared caches may keep it for a year; a missing image or a failed read is
// private like any other /api response.
func TestNoticeImageKeepsItsImmutableCachePolicy(t *testing.T) {
	db := setupRouterAuthzTest(t)
	disableGlobalAPIRateLimit(t)
	engine := newAccessTokenScopeTestEngine(t)
	gzipped := map[string]string{"Accept-Encoding": "gzip"}
	// A 1x1 lossless WebP.
	data, err := base64.StdEncoding.DecodeString("UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA==")
	require.NoError(t, err)
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])
	path := "/api/notice/image/" + hash + ".webp"

	// The notice_images table does not exist yet, so the read fails.
	failed := cacheHeaderRequest(engine, http.MethodGet, path, gzipped)
	require.Equal(t, http.StatusInternalServerError, failed.Code)
	assertNoSharedCache(t, failed, "failed image read")

	require.NoError(t, db.AutoMigrate(&model.NoticeImage{}))
	require.NoError(t, model.SaveNoticeImage(&model.NoticeImage{Hash: hash, MimeType: "image/webp", Size: len(data),
		Data: model.LongText(base64.StdEncoding.EncodeToString(data)), CreatedAt: time.Now().Unix()}))

	first := cacheHeaderRequest(engine, http.MethodGet, path, gzipped)
	require.Equal(t, http.StatusOK, first.Code)
	assert.Equal(t, data, first.Body.Bytes())
	assert.Equal(t, "image/webp", first.Header().Get("Content-Type"))
	assert.Empty(t, first.Header().Get("Content-Encoding"), "images are not gzipped")
	revalidated := cacheHeaderRequest(engine, http.MethodGet, path, map[string]string{"Accept-Encoding": "gzip", "If-None-Match": `"` + hash + `"`})
	assert.Equal(t, http.StatusNotModified, revalidated.Code)
	for name, response := range map[string]*httptest.ResponseRecorder{"image": first, "revalidated image": revalidated} {
		assert.Equal(t, "public, max-age=31536000, immutable", response.Header().Get("Cache-Control"), name)
		assert.Equal(t, `"`+hash+`"`, response.Header().Get("ETag"), name)
		assert.Equal(t, "nosniff", response.Header().Get("X-Content-Type-Options"), name)
		assert.Equal(t, "default-src 'none'; img-src 'self'; style-src 'unsafe-inline'; sandbox", response.Header().Get("Content-Security-Policy"), name)
		assert.Equal(t, []string{"Accept-Encoding"}, response.Header().Values("Vary"), name)
		for _, header := range []string{"Pragma", "Expires", "X-Accel-Expires", "CDN-Cache-Control", "Surrogate-Control", middleware.AuthUserIDHeader} {
			assert.Empty(t, response.Header().Values(header), "%s %s", name, header)
		}
	}

	missing := cacheHeaderRequest(engine, http.MethodGet, "/api/notice/image/"+strings.Repeat("0", 64)+".webp", gzipped)
	assert.Equal(t, http.StatusNotFound, missing.Code)
	assertNoSharedCache(t, missing, "missing image")
	assert.Empty(t, missing.Header().Get("ETag"))
}

// An authenticated dashboard response names the user it was computed for,
// so the console can refuse a foreign response replayed by a cache. Anonymous,
// refused and API-key responses name nobody.
func TestDashboardResponsesEchoTheAuthenticatedUser(t *testing.T) {
	// The relay database setup initializes the dialect's column quoting that
	// the API key lookup needs; the dashboard tables are added to it.
	setupRelayRouterTestDB(t)
	db := model.DB
	require.NoError(t, db.AutoMigrate(&model.UserSession{}, &model.AuditLog{}, &model.UserAccessToken{}, &model.Option{}, &model.CasbinRule{}, &model.AuthzRole{}, &model.NoticePopupAck{}))
	require.NoError(t, model.EnsureLegacyAccessTokenRetireAt(time.Now().Unix()))
	require.NoError(t, authz.Init(db))
	disableGlobalAPIRateLimit(t)
	userID, pat := createRouterTokenUser(t, db, "echo-user", common.RoleCommonUser, "profile:read", "api_key:read")
	require.NoError(t, db.Create(&model.Token{UserId: userID, Name: "relay", Key: "echorelaykey", Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}).Error)
	engine := newAccessTokenScopeTestEngine(t)
	bearer := map[string]string{"Authorization": "Bearer " + pat}

	self := cacheHeaderRequest(engine, http.MethodGet, "/api/user/self", bearer)
	require.Equal(t, http.StatusOK, self.Code, self.Body.String())
	var body struct {
		Success bool `json:"success"`
		Data    struct {
			ID int `json:"id"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(self.Body.Bytes(), &body))
	require.True(t, body.Success, self.Body.String())
	assert.Equal(t, []string{strconv.Itoa(userID)}, self.Header().Values(middleware.AuthUserIDHeader))
	assert.Equal(t, strconv.Itoa(body.Data.ID), self.Header().Get(middleware.AuthUserIDHeader))
	assertNoSharedCache(t, self, "GET /api/user/self")

	tokens := cacheHeaderRequest(engine, http.MethodGet, "/api/token/", bearer)
	require.Equal(t, http.StatusOK, tokens.Code, tokens.Body.String())
	assert.Equal(t, []string{strconv.Itoa(userID)}, tokens.Header().Values(middleware.AuthUserIDHeader))
	assertNoSharedCache(t, tokens, "GET /api/token/")

	// Public answers never name the user who asked for them, or every other
	// visitor's console would refuse a copy a cache kept anyway.
	for _, path := range []string{"/api/status", "/api/notice/popup", "/api/notice/popup/state"} {
		public := cacheHeaderRequest(engine, http.MethodGet, path, bearer)
		require.Equal(t, http.StatusOK, public.Code, path)
		assert.Empty(t, public.Header().Values(middleware.AuthUserIDHeader), path)
	}

	// The notice popup acknowledgement is a write that only a browser session
	// may make: it names its user and is never stored either.
	now := time.Now().Unix()
	require.NoError(t, model.CreateUserSession(&model.UserSession{SID: "echo-session", UserID: userID, Version: 1, UserAuthVersion: 1, Status: model.UserSessionStatusActive,
		RefreshHash: "refresh-echo-session", LoginMethod: "password", LastActiveAt: now, ExpiresAt: now + 3600}))
	sessionJWT, _, err := service.IssueAccessToken(service.AuthIdentity{UserID: userID, SessionID: "echo-session", UserAuthVersion: 1, SessionVersion: 1})
	require.NoError(t, err)
	ackRequest := httptest.NewRequest(http.MethodPost, "/api/user/notice_popup/ack", strings.NewReader(`{"revision":1}`))
	ackRequest.Header.Set("Authorization", "Bearer "+sessionJWT)
	ackRequest.Header.Set("Content-Type", "application/json")
	ack := httptest.NewRecorder()
	engine.ServeHTTP(ack, ackRequest)
	require.Equal(t, http.StatusOK, ack.Code, ack.Body.String())
	assert.Contains(t, ack.Body.String(), `"success":true`)
	assert.Equal(t, []string{strconv.Itoa(userID)}, ack.Header().Values(middleware.AuthUserIDHeader))
	assertNoSharedCache(t, ack, "POST /api/user/notice_popup/ack")

	refused := cacheHeaderRequest(engine, http.MethodGet, "/api/user/self", map[string]string{"Authorization": "Bearer invalid"})
	assert.Equal(t, http.StatusUnauthorized, refused.Code)
	relay := cacheHeaderRequest(engine, http.MethodGet, "/dashboard/billing/usage", map[string]string{"Authorization": "Bearer sk-echorelaykey"})
	assert.Equal(t, http.StatusOK, relay.Code, relay.Body.String())
	// Open pages poll the popup state at one URL, so unlike the popup content
	// it is never stored or revalidated by a shared cache, with or without a
	// credential (TestPerUserResponsesForbidSharedCaches covers visitors).
	popupState := cacheHeaderRequest(engine, http.MethodGet, "/api/notice/popup/state", bearer)
	for name, response := range map[string]*httptest.ResponseRecorder{
		"refused credential":       refused,
		"anonymous status":         cacheHeaderRequest(engine, http.MethodGet, "/api/status", nil),
		"popup state with a token": popupState,
		"relay key":                relay,
	} {
		assert.Empty(t, response.Header().Values(middleware.AuthUserIDHeader), name)
		assertNoSharedCache(t, response, name)
	}
	assert.Empty(t, popupState.Header().Values("ETag"))
}
