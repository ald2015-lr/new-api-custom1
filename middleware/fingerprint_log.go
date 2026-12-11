package middleware

import (
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
)

// FingerprintPublicLogContextKey is set to true on a request to the public
// transparency log routes that FingerprintPublicLog let through anonymously,
// and to false on one it sent through RootAuth. The handlers choose their
// Cache-Control by it.
const FingerprintPublicLogContextKey = "fingerprint_public_log"

// FingerprintPublicLog lets anonymous callers through only while model
// fingerprint audits are enabled and fingerprint_setting.public_log_enabled is
// on; otherwise it applies RootAuth(), so the operator can run fpverify with a
// root personal access token (scope ops:read, --bearer-env) before going
// public. A root-gated response is never cached.
func FingerprintPublicLog() gin.HandlerFunc {
	rootAuth := RootAuth()
	return func(c *gin.Context) {
		s := operation_setting.GetFingerprintSetting()
		if s.Enabled && s.PublicLogEnabled {
			c.Set(FingerprintPublicLogContextKey, true)
			c.Next()
			return
		}
		c.Set(FingerprintPublicLogContextKey, false)
		c.Header("Cache-Control", "private, no-store")
		rootAuth(c)
	}
}

// FingerprintPublicStatus admits signed-in users while audits are enabled
// and fingerprint_setting.public_status_enabled is on; otherwise RootAuth.
// The decision is made on every request and never cached.
func FingerprintPublicStatus() gin.HandlerFunc {
	userAuth, rootAuth := UserAuth(), RootAuth()
	return func(c *gin.Context) {
		s := operation_setting.GetFingerprintSetting()
		if s.Enabled && s.PublicStatusEnabled {
			userAuth(c)
			return
		}
		rootAuth(c)
	}
}
