package controller

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
)

// An OAuth flow started by POST /api/oauth/state is bound to the browser that
// started it: the response sets an HttpOnly cookie holding a random nonce, the
// flow stores only the nonce's SHA-256, and the callback must present the
// nonce (OWASP ASVS 5.0 V10.1.2). A callback link forwarded to another browser
// or opened in another app's browser is refused, which closes login CSRF.
// Verification needs no secret and no node-local state, so every node of a
// site verifies a flow another node started.
//
// The cookie keeps up to four nonces, newest first, so overlapping flows of
// one browser (two tabs, a bind popup) all complete. It is scoped to
// /api/oauth without a __Host- prefix, which requires Path=/, and is Secure
// with SESSION_COOKIE_SECURE, like the refresh cookie.
const (
	oauthBrowserBindingCookie   = "new_api_oauth_binding"
	oauthBrowserBindingPath     = "/api/oauth"
	oauthBrowserBindingKept     = 4
	oauthBrowserMismatchCode    = "OAUTH_BROWSER_MISMATCH"
	oauthBrowserMismatchMessage = "This authorization was not started in this browser. Please start again from this browser."
)

// oauthBrowserBindingNonceBytes is the entropy of a nonce: 256 bits, which
// base64url encodes in 43 characters.
const oauthBrowserBindingNonceBytes = 32

// newOAuthBrowserBinding returns the binding cookie to send (a fresh nonce
// followed by up to three earlier nonces of this browser) and the SHA-256 of
// the fresh nonce, which is all the flow stores.
func newOAuthBrowserBinding(c *gin.Context) (*http.Cookie, string, error) {
	raw := make([]byte, oauthBrowserBindingNonceBytes)
	if _, err := rand.Read(raw); err != nil {
		return nil, "", err
	}
	fresh := base64.RawURLEncoding.EncodeToString(raw)
	nonces := []string{fresh}
	for _, nonce := range oauthBrowserBindingNonces(c) {
		if len(nonces) == oauthBrowserBindingKept {
			break
		}
		if !slices.Contains(nonces, nonce) {
			nonces = append(nonces, nonce)
		}
	}
	return &http.Cookie{
		Name:     oauthBrowserBindingCookie,
		Value:    strings.Join(nonces, "."),
		Path:     oauthBrowserBindingPath,
		MaxAge:   int(oauthAuthFlowTTL / time.Second),
		Expires:  time.Now().Add(oauthAuthFlowTTL),
		HttpOnly: true,
		Secure:   common.SessionCookieSecure,
		SameSite: http.SameSiteLaxMode,
	}, oauthBrowserBindingHash(fresh), nil
}

// oauthBrowserBindingMatches reports whether a nonce in the request's binding
// cookie hashes to the flow's binding (constant-time comparison).
func oauthBrowserBindingMatches(c *gin.Context, binding string) bool {
	matched := false
	for _, nonce := range oauthBrowserBindingNonces(c) {
		if subtle.ConstantTimeCompare([]byte(oauthBrowserBindingHash(nonce)), []byte(binding)) == 1 {
			matched = true
		}
	}
	return matched
}

// oauthBrowserBindingNonces returns the well-formed nonces of the request's
// binding cookie, at most oauthBrowserBindingKept of them. Entries that are
// not 43 base64url characters decoding to 32 bytes are dropped.
func oauthBrowserBindingNonces(c *gin.Context) []string {
	value, err := c.Cookie(oauthBrowserBindingCookie)
	if err != nil {
		return nil
	}
	var nonces []string
	for nonce := range strings.SplitSeq(value, ".") {
		if len(nonces) == oauthBrowserBindingKept {
			break
		}
		decoded, err := base64.RawURLEncoding.DecodeString(nonce)
		if err != nil || len(decoded) != oauthBrowserBindingNonceBytes {
			continue
		}
		nonces = append(nonces, nonce)
	}
	return nonces
}

func oauthBrowserBindingHash(nonce string) string {
	sum := sha256.Sum256([]byte(nonce))
	return hex.EncodeToString(sum[:])
}
