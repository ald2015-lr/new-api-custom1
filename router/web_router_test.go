package router

import (
	"embed"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

//go:embed testdata/dist
var webRouterTestFS embed.FS

const webRouterTestIndex = "<!doctype html><html><body>spa</body></html>"

// webRouterTestPrivateIndex stands for the index page without the analytics
// scripts.
const webRouterTestPrivateIndex = "<!doctype html><html><body>spa, no analytics</body></html>"

func newWebRouterTest(t *testing.T) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)

	engine := gin.New()
	require.NoError(t, engine.SetTrustedProxies(nil))
	SetWebRouter(engine, WebAssets{
		BuildFS:          webRouterTestFS,
		IndexPage:        []byte(webRouterTestIndex),
		PrivateIndexPage: []byte(webRouterTestPrivateIndex),
		DistPath:         "testdata/dist",
	}, func(c *gin.Context) { c.Next() })
	return engine
}

func performWebRequest(handler http.Handler, path string, remoteAddr string, headers map[string]string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.RemoteAddr = remoteAddr
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	handler.ServeHTTP(recorder, request)
	return recorder
}

func TestWebRouterServesHashedAssetsAsImmutableWithETag(t *testing.T) {
	engine := newWebRouterTest(t)

	response := performWebRequest(engine, "/static/js/app.js", "192.0.2.10:1234", nil)
	require.Equal(t, http.StatusOK, response.Code)
	assert.Contains(t, response.Header().Get("Content-Type"), "javascript")
	assert.Equal(t, "public, max-age=31536000, immutable", response.Header().Get("Cache-Control"))
	assert.Equal(t, `"static/js/app.js"`, response.Header().Get("ETag"))
	assert.Equal(t, "nosniff", response.Header().Get("X-Content-Type-Options"))
	assert.Equal(t, "console.log(\"app\");\n", response.Body.String())

	revalidated := performWebRequest(engine, "/static/js/app.js", "192.0.2.10:1234", map[string]string{
		"If-None-Match": `"static/js/app.js"`,
	})
	assert.Equal(t, http.StatusNotModified, revalidated.Code)
	assert.Empty(t, revalidated.Body.String())

	// A client with gzip but without brotli takes the precompressed gzip path;
	// each encoding has its own entity tag.
	gzipped := performWebRequest(engine, "/static/js/app.js", "192.0.2.10:1234", map[string]string{
		"Accept-Encoding": "gzip, deflate",
	})
	require.Equal(t, http.StatusOK, gzipped.Code)
	assert.Equal(t, "gzip", gzipped.Header().Get("Content-Encoding"))
	assert.Equal(t, `"static/js/app.js-gzip"`, gzipped.Header().Get("ETag"))
	assert.Equal(t, "Accept-Encoding", gzipped.Header().Get("Vary"))
	// A copy stored under the tag servers sent with gzip bodies before
	// per-encoding tags still revalidates.
	gzipRevalidated := performWebRequest(engine, "/static/js/app.js", "192.0.2.10:1234", map[string]string{
		"Accept-Encoding": "gzip, deflate",
		"If-None-Match":   `W/"other", "static/js/app.js"`,
	})
	assert.Equal(t, http.StatusNotModified, gzipRevalidated.Code)
	assert.Empty(t, gzipRevalidated.Body.String())
	assert.Empty(t, gzipRevalidated.Header().Get("Content-Encoding"))

	// Browsers accept brotli and get the embedded app.js.br the web build
	// wrote next to the file.
	brotli := performWebRequest(engine, "/static/js/app.js", "192.0.2.10:1234", map[string]string{
		"Accept-Encoding": "gzip, deflate, br, zstd",
	})
	require.Equal(t, http.StatusOK, brotli.Code)
	assert.Equal(t, "br", brotli.Header().Get("Content-Encoding"))
	assert.Equal(t, `"static/js/app.js-br"`, brotli.Header().Get("ETag"))
	assert.Equal(t, "Accept-Encoding", brotli.Header().Get("Vary"))
	assert.Equal(t, "public, max-age=31536000, immutable", brotli.Header().Get("Cache-Control"))
	assert.Contains(t, brotli.Header().Get("Content-Type"), "javascript")
	embeddedBrotli, err := webRouterTestFS.ReadFile("testdata/dist/static/js/app.js.br")
	require.NoError(t, err)
	assert.Equal(t, embeddedBrotli, brotli.Body.Bytes())
	brotliRevalidated := performWebRequest(engine, "/static/js/app.js", "192.0.2.10:1234", map[string]string{
		"Accept-Encoding": "gzip, deflate, br, zstd",
		"If-None-Match":   `"static/js/app.js-br"`,
	})
	assert.Equal(t, http.StatusNotModified, brotliRevalidated.Code)
	assert.Equal(t, `"static/js/app.js-br"`, brotliRevalidated.Header().Get("ETag"))
	assert.Empty(t, brotliRevalidated.Body.String())
}

func TestWebRouterMissingChunkIs404NotIndexHTML(t *testing.T) {
	engine := newWebRouterTest(t)

	response := performWebRequest(engine, "/static/js/async/1234.deadbeef.js", "192.0.2.11:1234", nil)
	assert.Equal(t, http.StatusNotFound, response.Code)
	assert.Equal(t, "no-store", response.Header().Get("Cache-Control"))
	assert.NotContains(t, response.Body.String(), "<html")
	assert.NotContains(t, response.Header().Get("Content-Type"), "text/html")
}

func TestWebRouterAPIMissesAreJSON404WithoutCache(t *testing.T) {
	engine := newWebRouterTest(t)

	for _, path := range []string{"/api/nope", "/v1/nope", "/assets/old.js", "/ai", "/ai/upscale", "/v1/ai/upscale"} {
		response := performWebRequest(engine, path, "192.0.2.12:1234", nil)
		assert.Equal(t, http.StatusNotFound, response.Code, path)
		assert.Contains(t, response.Header().Get("Cache-Control"), "no-store", path)
		assert.Contains(t, response.Header().Get("Content-Type"), "application/json", path)
	}
}

func TestWebRouterSPAFallbackIsNeverStoredHTML(t *testing.T) {
	engine := newWebRouterTest(t)

	for _, path := range []string{"/", "/?utm=1", "/console/token", "/index.html"} {
		response := performWebRequest(engine, path, "192.0.2.13:1234", nil)
		if path == "/index.html" {
			// The embedded FS redirects /index.html to ./; the redirected
			// request is then answered like "/".
			assert.Equal(t, http.StatusMovedPermanently, response.Code, path)
			continue
		}
		assert.Equal(t, http.StatusOK, response.Code, path)
		assert.Equal(t, "no-store", response.Header().Get("Cache-Control"), path)
		assert.Contains(t, response.Header().Get("Content-Type"), "text/html", path)
		assert.Equal(t, webRouterTestIndex, response.Body.String(), path)
	}
}

func TestWebRouterRateLimitSkipsEmbeddedAssets(t *testing.T) {
	previousEnable := common.GlobalWebRateLimitEnable
	previousNum := common.GlobalWebRateLimitNum
	previousDuration := common.GlobalWebRateLimitDuration
	previousRedis := common.RedisEnabled
	t.Cleanup(func() {
		common.GlobalWebRateLimitEnable = previousEnable
		common.GlobalWebRateLimitNum = previousNum
		common.GlobalWebRateLimitDuration = previousDuration
		common.RedisEnabled = previousRedis
	})
	common.GlobalWebRateLimitEnable = true
	common.GlobalWebRateLimitNum = 2
	common.GlobalWebRateLimitDuration = 180
	common.RedisEnabled = false

	// The limiter is built when the router is set up, so it must see the
	// values above.
	engine := newWebRouterTest(t)
	remoteAddr := "192.0.2.14:1234"

	for i := 0; i < 5; i++ {
		response := performWebRequest(engine, "/static/js/app.js", remoteAddr, nil)
		assert.Equal(t, http.StatusOK, response.Code, "asset request %d must not be rate limited", i)
	}

	assert.Equal(t, http.StatusOK, performWebRequest(engine, "/console", remoteAddr, nil).Code)
	assert.Equal(t, http.StatusOK, performWebRequest(engine, "/console/token", remoteAddr, nil).Code)
	limited := performWebRequest(engine, "/console/log", remoteAddr, nil)
	assert.Equal(t, http.StatusTooManyRequests, limited.Code)
	assert.Equal(t, "180", limited.Header().Get("Retry-After"))
	assert.Equal(t, "no-store", limited.Header().Get("Cache-Control"))

	// Assets keep flowing for the same client even after the page budget is spent.
	assert.Equal(t, http.StatusOK, performWebRequest(engine, "/static/js/app.js", remoteAddr, nil).Code)
}

// The reset page's address carries the reset token, so its document tells
// browsers never to send the address to another host as a Referer, and it is
// the index page without the analytics scripts, which report the full
// address (query string included) to the analytics provider. The SPA router
// matches paths without regard to case, so the server does too. Other pages
// keep the browser default and the analytics.
func TestWebRouterResetPageSendsNoReferrerAndNoAnalytics(t *testing.T) {
	engine := newWebRouterTest(t)

	for _, path := range []string{"/user/reset?token=pr1abc", "/reset?token=pr1abc", "/user/reset/", "/User/Reset?token=pr1abc"} {
		response := performWebRequest(engine, path, "192.0.2.15:1234", nil)
		assert.Equal(t, http.StatusOK, response.Code, path)
		assert.Equal(t, "no-referrer", response.Header().Get("Referrer-Policy"), path)
		assert.Equal(t, webRouterTestPrivateIndex, response.Body.String(), path)
	}
	for _, path := range []string{"/sign-in", "/forgot-password", "/user/reset-other"} {
		response := performWebRequest(engine, path, "192.0.2.15:1234", nil)
		assert.Empty(t, response.Header().Get("Referrer-Policy"), path)
		assert.Equal(t, webRouterTestIndex, response.Body.String(), path)
	}
}
