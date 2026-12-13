package router

import (
	"embed"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/controller"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/gin-contrib/gzip"
	"github.com/gin-gonic/gin"
)

const defaultWebDistPath = "web/dist"

// WebAssets holds the embedded dashboard frontend assets.
type WebAssets struct {
	BuildFS   embed.FS
	IndexPage []byte
	// PrivateIndexPage is IndexPage without the analytics scripts, for the
	// pages whose address carries a secret. Empty means IndexPage has none.
	PrivateIndexPage []byte
	// DistPath is the directory inside BuildFS that holds the built
	// frontend; it defaults to web/dist and only tests override it.
	DistPath string
}

func SetWebRouter(router *gin.Engine, assets WebAssets, pluginDispatcher gin.HandlerFunc) {
	distPath := assets.DistPath
	if distPath == "" {
		distPath = defaultWebDistPath
	}
	frontendFS := common.EmbedFolder(assets.BuildFS, distPath)
	compress := gzip.Gzip(gzip.DefaultCompression)

	router.NoRoute(
		pluginDispatcher,
		middleware.RouteTag("web"),
		func(c *gin.Context) {
			// ServeFrontendFiles sends build files already compressed.
			if !frontendFS.Exists("/", c.Request.URL.Path) {
				compress(c)
			}
		},
		middleware.AccessTokenAudit(),
		// Build files get their own (by default disabled) limiter, so only the
		// SPA HTML fallback and 404s count against GLOBAL_WEB_RATE_LIMIT. A cold
		// load needs dozens of hashed chunks; counting them made the per-IP
		// budget run out mid-navigation and the 429 on a route chunk surfaced
		// as the dashboard's generic error page.
		middleware.GlobalWebRateLimit(frontendFS),
		middleware.Cache(),
		middleware.ServeFrontendFiles(frontendFS),
		func(c *gin.Context) {
			requestPath := c.Request.URL.Path
			if strings.HasPrefix(requestPath, "/static/") {
				// A hashed chunk that no longer exists (a tab left open across
				// a deploy) must fail the import loudly instead of handing
				// index.html to a <script> tag.
				c.Header("Cache-Control", "no-store")
				c.String(http.StatusNotFound, "404 page not found")
				return
			}
			// /ai/ is NovelAI's API prefix: only its billed routes are
			// served, any other path is an API miss. So is /ai itself, where
			// the trailing-slash redirect sends /ai/.
			if strings.HasPrefix(requestPath, "/v1") || strings.HasPrefix(requestPath, "/api") || strings.HasPrefix(requestPath, "/assets") || requestPath == "/ai" || strings.HasPrefix(requestPath, "/ai/") {
				c.Header("Cache-Control", "no-store")
				controller.RelayNotFound(c)
				return
			}
			indexPage := assets.IndexPage
			// The SPA router matches paths without regard to case.
			if page := strings.TrimSuffix(requestPath, "/"); strings.EqualFold(page, "/user/reset") || strings.EqualFold(page, "/reset") {
				// The address of the reset page carries the reset token: no
				// browser may send it to another host (the site logo, say)
				// in a Referer header, and no analytics script may report
				// it (GA4 and Umami send the query string by default).
				c.Header("Referrer-Policy", "no-referrer")
				if len(assets.PrivateIndexPage) > 0 {
					indexPage = assets.PrivateIndexPage
				}
			}
			c.Header("Cache-Control", "no-cache")
			c.Data(http.StatusOK, "text/html; charset=utf-8", indexPage)
		},
	)
}
