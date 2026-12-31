package controller

import (
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"

	"github.com/gin-gonic/gin"
)

// Longest typed values kept in an audit row, in runes.
const (
	auditIdentifierMaxRunes = 64
	auditEmailMaxRunes      = 254
)

// auditTypedValue is a login name or an email address a client typed, as an
// audit row keeps it. Users sometimes type their password into the name box,
// and such a value matches no account, so a value that names no account and
// is not an email address is not stored at all: the row keeps "…", its
// length and its fingerprint (auditIdentifierFingerprint), which links
// repeated attempts with the same value without revealing it.
type auditTypedValue struct {
	value       string // what params and content show
	length      int    // runes of the trimmed value; set only when masked
	fingerprint string // set only when masked
}

func newAuditTypedValue(typed string, maxRunes int, matchesAccount bool) auditTypedValue {
	typed = strings.TrimSpace(typed)
	if typed != "" && !matchesAccount && common.Validate.Var(typed, "email") != nil {
		return auditTypedValue{value: "…", length: utf8.RuneCountInString(typed), fingerprint: auditIdentifierFingerprint(typed)}
	}
	if utf8.RuneCountInString(typed) > maxRunes {
		typed = string([]rune(typed)[:maxRunes])
	}
	return auditTypedValue{value: typed}
}

// auditIdentifierFingerprint returns the first 8 hex characters of the
// HMAC-SHA256 of a trimmed typed value, keyed with
// common.AuditFingerprintSecret(), which is never stored in the database: the
// same value gives the same fingerprint while the key stays the same, and
// without the key the fingerprint tells nothing about the value.
func auditIdentifierFingerprint(trimmed string) string {
	return common.GenerateHMACWithKey([]byte("audit-identifier-v1:"+common.AuditFingerprintSecret()), trimmed)[:8]
}

// apply stores the value under key in params and, when masked, its length
// and fingerprint.
func (typed auditTypedValue) apply(key string, params map[string]any) {
	params[key] = typed.value
	if typed.fingerprint == "" {
		return
	}
	params["identifier_length"] = typed.length
	params["identifier_fingerprint"] = typed.fingerprint
}

// lookupResetAccount returns the account with exactly this address, or nil.
func lookupResetAccount(email string) *model.User {
	if common.Validate.Var(email, "required,email") != nil {
		return nil
	}
	user, err := model.GetUniqueUserByEmail(email)
	if err != nil {
		return nil
	}
	return user
}

// passwordResetRequest collects the outcome of one GET /api/reset_password
// request; record writes its audit row.
type passwordResetRequest struct {
	email        string
	origin       model.AuditLog // the request, for the row of the worker
	lang         string         // the language the request states, for a user without one
	host         string         // the Host header
	user         *model.User
	outcome      string // sent, not_registered, send_failed, cooldown, daily_limit, captcha_failed, invalid_email, privileged_review_required
	detail       string // send_failed only: smtp_error, store_error, email_ambiguous, lookup_error, busy, password_login_off
	code         string // refusal code
	waitSeconds  int64
	linkID       int64  // the stored link (sent, or send_failed with smtp_error)
	validMinutes int    // validity of that link
	linkHost     string // host of ServerAddress, when it differs from requestHost
	requestHost  string
}

// auditOrigin are the columns of an audit row that describe its request, for
// a row that is written after the request was answered. That row is written
// without the Gin context, which belongs to another request by then.
func auditOrigin(c *gin.Context) model.AuditLog {
	return model.AuditLog{RequestId: c.GetString(common.RequestIdKey), AuthMethod: "session", Ip: c.ClientIP(),
		UserAgent: c.Request.UserAgent(), Method: c.Request.Method, Route: c.FullPath()}
}

// record writes the row; c is nil once the request has been answered.
func (request *passwordResetRequest) record(c *gin.Context) {
	if request.outcome == "" {
		return
	}
	user := request.user
	isAddress := common.Validate.Var(request.email, "required,email") == nil
	if user == nil && isAddress {
		user = lookupResetAccount(request.email)
	}
	params := map[string]any{"outcome": request.outcome}
	newAuditTypedValue(request.email, auditEmailMaxRunes, isAddress).apply("email", params)
	if request.detail != "" {
		params["detail"] = request.detail
	}
	if request.code != "" {
		params["code"] = request.code
	}
	if request.waitSeconds > 0 {
		params["wait_seconds"] = request.waitSeconds
	}
	if request.linkID > 0 {
		params["link_id"], params["valid_minutes"] = request.linkID, request.validMinutes
	}
	if request.linkHost != "" {
		params["link_host"], params["request_host"] = request.linkHost, request.requestHost
	}
	action := "user.password_reset_request"
	row := request.origin
	row.Category, row.Action, row.Content = model.AuditCategoryLogin, action, auditContentEN(action, params)
	row.Other = model.AuditOther{UserAgent: row.UserAgent, Op: &model.AuditOperation{Action: action, Params: params}}
	row.ActorRole, row.Success = common.RoleCommonUser, request.outcome == "sent"
	if user != nil && user.Id > 0 {
		row.UserId, row.Username, row.ActorRole = user.Id, user.Username, user.Role
	}
	model.RecordAuditLog(c, row)
}

// recordPasswordResetAudit writes the row of one POST /api/user/reset
// request: user.password_reset on success, else user.password_reset_failed
// with the reason (invalid_request, malformed, unknown, expired, used,
// revoked, mismatch, server_error; rows written before reset links were
// stored in the database say invalid_link). params carries "email", the
// address the link was mailed to, only when the link is known, so the email
// filter finds the row; user is the link's account or nil. The token, its
// hash and the new password never enter the row.
func recordPasswordResetAudit(c *gin.Context, user *model.User, reason string, params map[string]any) {
	other := model.AuditOther{UserAgent: c.Request.UserAgent()}
	action := "user.password_reset"
	if reason != "" {
		action = "user.password_reset_failed"
		params["reason"] = reason
	}
	recordAuthGuardAudit(c, user, action, params, other, reason == "")
}

// privilegedSignInPaused reports whether the privileged sign-in review hold
// applies to user: while it is on (common.PrivilegedSignInReviewRequired),
// accounts with the admin role or higher get no OIDC, custom OAuth or WeChat
// sign-in and no password reset email. Those sign-ins trust an identity
// endpoint and the reset link trusts mail delivery and ServerAddress, which
// admins may change, so a change by an admin waits for root's review before
// it can reach root or another administrator.
func privilegedSignInPaused(user *model.User) bool {
	return common.PrivilegedSignInReviewRequired && user != nil && user.Role >= common.RoleAdminUser
}

// refusePausedPrivilegedSignIn answers a sign-in the hold refused, without a
// session, and writes its user.login_failed row (reason
// privileged_review_required) to the account.
func refusePausedPrivilegedSignIn(c *gin.Context, user *model.User) {
	method := loginMethodFromContext(c)
	params := map[string]any{"method": method, "reason": "privileged_review_required"}
	newAuditTypedValue(user.Username, auditIdentifierMaxRunes, true).apply("identifier", params)
	recordAuthGuardAudit(c, user, "user.login_failed", params, model.AuditOther{LoginMethod: method, UserAgent: c.Request.UserAgent()}, false)
	common.ApiErrorT(c, "Sign-in with this method is paused for administrator accounts until root reviews the sign-in settings")
}

// holdPrivilegedSignIns turns the privileged sign-in review hold on, for a
// change by an actor below root that the hold covers (a custom OAuth
// provider). Its audit row leaves the request's own fallback audit row in
// place.
func holdPrivilegedSignIns(c *gin.Context) error {
	if common.PrivilegedSignInReviewRequired {
		return nil
	}
	if err := model.UpdateOption(model.PrivilegedSignInReviewOptionKey, "true"); err != nil {
		return err
	}
	recordManageAuditRow(c, 0, "option.update", map[string]any{"key": model.PrivilegedSignInReviewOptionKey})
	return nil
}

// recordAuthGuardAudit writes a login-category row of this feature. The row
// belongs to the account when it names one, else to no user with the common
// user role (a valid role, so administrators see the row).
func recordAuthGuardAudit(c *gin.Context, user *model.User, action string, params map[string]any, other model.AuditOther, success bool) {
	entry := model.LoginAuditEntry{ActorRole: common.RoleCommonUser, Action: action, Content: auditContentEN(action, params), Params: params, Other: other, Success: success}
	if user != nil && user.Id > 0 {
		entry.UserId, entry.Username, entry.ActorRole = user.Id, user.Username, user.Role
	}
	model.RecordLoginAudit(c, entry)
}

// writePasswordResetLimited answers a reset email request the per-email
// limit refused (HTTP 200, the code and the seconds to wait). The texts say
// the email may come late or land in the spam folder, and that every link
// already sent works once until it expires, so users stop asking again.
func writePasswordResetLimited(c *gin.Context, refusal *middleware.PasswordResetEmailRefusal) {
	minutes := passwordResetLinkValidMinutes()
	message := common.NewMessage("A password reset email was requested for this address recently. Please wait {{seconds}} seconds and try again. The email can take a few minutes to arrive and may be in your spam folder. Every link in these emails works once, for {{minutes}} minutes after it was sent.",
		map[string]any{"seconds": refusal.WaitSeconds, "minutes": minutes})
	if refusal.Code == middleware.PasswordResetEmailDailyLimitCode {
		message = common.NewMessage("Too many password reset emails were requested for this address in the last 24 hours. Please try again later or contact the administrator. Emails already sent can take a few minutes to arrive and may be in your spam folder. Every link in them works once, for {{minutes}} minutes after it was sent.",
			map[string]any{"minutes": minutes})
	}
	common.ApiErrorStatus(c, http.StatusOK, message, gin.H{"code": refusal.Code, "wait_seconds": refusal.WaitSeconds})
}

// writeLoginLocked answers a password login (or its two-factor step)
// refused by the login lockout: HTTP 200, LOGIN_LOCKED, the seconds and the
// whole minutes to wait. The answer is the same for known and unknown names.
func writeLoginLocked(c *gin.Context, waitSeconds int64) {
	minutes := max((waitSeconds+59)/60, 1)
	message := common.NewMessage("Too many failed sign-in attempts. Please try again in {{minutes}} minutes or reset your password.", map[string]any{"minutes": minutes})
	common.ApiErrorStatus(c, http.StatusOK, message, gin.H{"code": middleware.LoginLockedCode, "wait_seconds": waitSeconds})
}

// loginFailure is one refused password login.
type loginFailure struct {
	account     *model.User
	looked      bool   // the account was looked up already (account nil: no account)
	identifier  string // the typed username or email, trimmed
	reason      string // invalid_credentials, disabled, locked, captcha_failed, invalid_request
	code        string // captcha_failed only
	waitSeconds int64  // while a lock is in effect
	lockStarted bool   // this failure started the lock
}

// recordLoginFailureAudit writes the user.login_failed row of a refused
// password login. A row about an account belongs to it, so the console shows
// which account was attacked and rows about root stay root-only; refusals
// before the lookup (captcha, request) look the account up for that only.
// The identifier is kept as typed when it names an account or is an email
// address; any other value is not stored (newAuditTypedValue).
func recordLoginFailureAudit(c *gin.Context, failure loginFailure) {
	account := failure.account
	if !failure.looked && account == nil && failure.identifier != "" {
		account, _ = model.FindPasswordLoginUser(failure.identifier)
	}
	params := map[string]any{"method": "password", "reason": failure.reason}
	other := model.AuditOther{LoginMethod: "password", UserAgent: c.Request.UserAgent()}
	newAuditTypedValue(failure.identifier, auditIdentifierMaxRunes, account != nil).apply("identifier", params)
	if failure.waitSeconds > 0 {
		params["wait_seconds"] = failure.waitSeconds
	}
	if failure.lockStarted {
		params["lock_started"] = true
	}
	if failure.code != "" {
		params["code"] = failure.code
	}
	recordAuthGuardAudit(c, account, "user.login_failed", params, other, false)
}

// recordLogin2FAFailureAudit writes the user.login_2fa_failed row of a
// refused two-factor step: reason invalid_code, twofa_locked or locked.
func recordLogin2FAFailureAudit(c *gin.Context, userID int, loginMethod string, reason string, waitSeconds int64, lockStarted bool) {
	account, err := model.GetUserById(userID, false)
	if err != nil {
		// The role is unknown, so the row stays root-only.
		account = &model.User{Id: userID}
	}
	params := map[string]any{"method": loginMethod, "reason": reason}
	if waitSeconds > 0 {
		params["wait_seconds"] = waitSeconds
	}
	if lockStarted {
		params["lock_started"] = true
	}
	other := model.AuditOther{LoginMethod: loginMethod, UserAgent: c.Request.UserAgent()}
	recordAuthGuardAudit(c, account, "user.login_2fa_failed", params, other, false)
}
