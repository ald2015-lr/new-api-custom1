package middleware

import "github.com/gin-gonic/gin"

// NoSharedCache marks a response as private to its requester. no-store and
// private tell standards-following caches not to keep it. Vary: * makes nginx
// (BaoTa's classic and proxy-project templates included, which ignore
// Cache-Control but not Vary) refuse to store it. X-Accel-Expires: 0 covers
// nginx setups that honour it. CDN-Cache-Control and Surrogate-Control
// address CDNs. Register it after gzip.Gzip: gzip sets "Vary: Accept-Encoding"
// before c.Next, and this middleware must overwrite that value.
func NoSharedCache() gin.HandlerFunc {
	return func(c *gin.Context) {
		header := c.Writer.Header()
		header.Set("Cache-Control", "no-store, no-cache, must-revalidate, private, max-age=0")
		header.Set("Pragma", "no-cache")
		header.Set("Expires", "0")
		header.Set("Vary", "*")
		header.Set("X-Accel-Expires", "0")
		header.Set("CDN-Cache-Control", "no-store")
		header.Set("Surrogate-Control", "no-store")
		c.Next()
	}
}

// AllowSharedCache lets a handler that serves public content restore its own
// cache policy below NoSharedCache. It drops the headers NoSharedCache added,
// sets Cache-Control and keeps the representation keyed by Accept-Encoding only.
func AllowSharedCache(c *gin.Context, cacheControl string) {
	header := c.Writer.Header()
	header.Del("Pragma")
	header.Del("Expires")
	header.Del("X-Accel-Expires")
	header.Del("CDN-Cache-Control")
	header.Del("Surrogate-Control")
	header.Set("Cache-Control", cacheControl)
	header.Set("Vary", "Accept-Encoding")
}
