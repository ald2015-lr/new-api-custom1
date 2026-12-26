package controller

import (
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/bytedance/gopkg/util/gopool"
	"github.com/gin-gonic/gin"
)

// Machine codes of the email step of a sign-in (also read by the web). A flow
// that ended is AUTH_FLOW_INVALID and an address that cannot be used is
// EMAIL_ADDRESS_REJECTED or EMAIL_ALREADY_TAKEN, as everywhere else.
const (
	loginEmailRequiredCode    = "LOGIN_EMAIL_REQUIRED"
	loginEmailWaitCode        = "LOGIN_EMAIL_WAIT"
	loginEmailLimitCode       = "LOGIN_EMAIL_LIMIT"
	loginEmailSendFailedCode  = "LOGIN_EMAIL_SEND_FAILED"
	loginEmailCodeInvalidCode = "LOGIN_EMAIL_CODE_INVALID"
	loginEmailChangedCode     = "LOGIN_EMAIL_CHANGED"
)

// loginTrustedBrowser is the verification method in the audit row of a sign-in
// that needed no code because the browser had entered one a moment ago.
const loginTrustedBrowser = "trusted_browser"

// startLoginEmailStep decides, after a right first step of an account without
// a stronger second one, whether the sign-in needs a code by email. It returns
// no challenge for a trusted browser.
func startLoginEmailStep(c *gin.Context, user *model.User) (*service.LoginChallenge, error) {
	account, err := model.GetUserById(user.Id, false)
	if err != nil {
		return nil, err
	}
	if account.AuthVersion != user.AuthVersion {
		return nil, model.ErrUserSessionInactive
	}
	trusted, err := service.LoginBrowserTrusted(c, account)
	if err != nil {
		return nil, err
	}
	if trusted {
		c.Set("login_verification_method", loginTrustedBrowser)
		return nil, nil
	}
	return service.StartLoginEmailVerification(account, loginMethodFromContext(c))
}

// SendLoginEmailCode mails a sign-in code to the account of a sign-in whose
// first step was right, or to the address the user wants to add to an account
// that has none, or has one that the site refuses and that a code has proved.
func SendLoginEmailCode(c *gin.Context) {
	var request struct {
		FlowToken string `json:"flow_token"`
		Email     string `json:"email"`
	}
	if common.DecodeJson(c.Request.Body, &request) != nil || request.FlowToken == "" {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	login, err := service.RequireLoginEmailVerification(request.FlowToken)
	if err != nil {
		writeLoginEmailError(c, nil, err)
		return
	}
	// Before the wait: a page that missed that the step needs an address now
	// must hear that first.
	email, isNew, err := login.Address(request.Email)
	if err != nil {
		writeLoginEmailError(c, login, err)
		return
	}
	if login.ResendWait() > 0 {
		writeLoginEmailError(c, login, service.ErrLoginEmailWait)
		return
	}
	ctx, userID, newAddress := c.Request.Context(), login.Account.Id, ""
	limited := func(wait int64) {
		writeLoginEmailLimit(c, wait)
		recordLoginEmailAudit(c, login, "user.login_email_code", map[string]any{"email": email, "outcome": "limit_reached", "wait_seconds": wait}, false)
	}
	if isNew {
		// The mail goes to an address nobody has confirmed: the limits of the
		// other mails of that kind apply too, and before the answer tells
		// whether another account uses it.
		newAddress = email
		if middleware.EmailVerificationRateLimit()(c); c.IsAborted() {
			return
		}
		if wait := middleware.TakeLoginEmailAddress(ctx, userID, email); wait > 0 {
			limited(wait)
			return
		}
		if err := model.EnsureEmailAvailable(email, userID); err != nil {
			writeLoginEmailError(c, login, err)
			return
		}
	}
	slot, wait := middleware.TakeLoginEmail(ctx, userID, newAddress)
	if wait > 0 {
		limited(wait)
		return
	}
	sent, err := login.SendCode(email, isNew, service.AccountMailLanguage(c, userID))
	if err != nil {
		slot.Release(ctx)
		writeLoginEmailError(c, login, err)
		if errors.Is(err, service.ErrLoginEmailDelivery) {
			logger.LogError(ctx, common.LogText("sign-in email code: the mail to user %d could not be sent: %v", userID, err))
			recordLoginEmailAudit(c, login, "user.login_email_code", map[string]any{"email": email, "outcome": "send_failed"}, false)
		}
		return
	}
	recordLoginEmailAudit(c, login, "user.login_email_code", map[string]any{"email": email, "outcome": "sent"}, true)
	common.ApiSuccess(c, sent)
}

// verifyLoginEmail finishes a sign-in with the code from the email, or asks for
// another address when the site refuses the one the code proved.
func verifyLoginEmail(c *gin.Context, flowToken, code string) {
	login, err := service.RequireLoginEmailVerification(flowToken)
	if err != nil {
		writeLoginEmailError(c, nil, err)
		return
	}
	// As in the two-factor step, a lock of the account holds here too while a
	// password started the sign-in. Wrong codes do not count toward it: the
	// flow has its own, lower maximum.
	if login.LoginMethod() == service.VerificationMethodPassword {
		attempt, wait := middleware.BeginLoginAttempt(c.Request.Context(), middleware.LoginLockSubjects(login.Account.Id, ""))
		attempt.Release(c.Request.Context())
		if wait > 0 {
			writeLoginLocked(c, wait)
			recordLoginEmailAudit(c, login, "user.login_email_failed", map[string]any{"reason": "locked", "wait_seconds": wait}, false)
			return
		}
	}
	attemptsLeft, err := login.CheckCode(code)
	if err != nil {
		params := map[string]any{"reason": "invalid_code", "attempts_left": attemptsLeft}
		switch {
		case errors.Is(err, service.ErrLoginEmailCodeInvalid) && attemptsLeft <= 0:
			params["flow_ended"] = true
			common.ApiErrorStatus(c, http.StatusOK, common.NewMessage("Too many incorrect codes. Please sign in again."), gin.H{"code": "AUTH_FLOW_INVALID"})
		case errors.Is(err, service.ErrLoginEmailCodeInvalid):
			common.ApiErrorStatus(c, http.StatusOK, common.NewMessage("The code is incorrect. Attempts left: {{attempts}}.", map[string]any{"attempts": attemptsLeft}),
				gin.H{"code": loginEmailCodeInvalidCode, "data": gin.H{"attempts_left": attemptsLeft}})
		case errors.Is(err, service.ErrLoginEmailCodeExpired):
			params["reason"] = "expired_code"
			writeLoginEmailCodeExpired(c, attemptsLeft)
		default:
			writeLoginEmailError(c, login, err)
			return
		}
		recordLoginEmailAudit(c, login, "user.login_email_failed", params, false)
		return
	}
	result, err := login.Complete(c.ClientIP(), c.Request.UserAgent())
	if result.Written {
		// The address is stored with the session, so the rest only reports it.
		reportLoginEmailWritten(c, login, result.Email, result.Previous)
	}
	if err != nil {
		if errors.Is(err, service.ErrLoginEmailCodeExpired) {
			writeLoginEmailCodeExpired(c, attemptsLeft)
			return
		}
		writeLoginEmailError(c, login, err)
		return
	}
	if result.Challenge != nil {
		common.ApiSuccess(c, result.Challenge)
		return
	}
	trustLoginBrowser(c, login.Account.Id, login.Account.AuthVersion, result.Email)
	completeVerifiedLoginResponse(c, result.Bundle, service.VerificationMethodEmail, nil)
}

// reportLoginEmailWritten does what follows an address changed in account
// settings, previous is "" when the account had none: cached account data, the
// audit row and the security notices.
func reportLoginEmailWritten(c *gin.Context, login *service.LoginEmailVerification, email, previous string) {
	userID := login.Account.Id
	if err := model.PublishUserAuthCache(userID); err != nil {
		logger.LogError(c.Request.Context(), common.LogText("sign-in email code: could not refresh the cached account of user %d: %v", userID, err))
	}
	if previous == "" {
		recordLoginEmailAudit(c, login, "user.login_email_bound", map[string]any{"email": email}, true)
	} else {
		recordLoginEmailAudit(c, login, "user.login_email_changed", map[string]any{"from": common.MaskEmailMiddle(previous), "to": common.MaskEmailMiddle(email)}, true)
	}
	lang := service.AccountMailLanguage(c, userID)
	// In the background: a slow mail server must not delay the sign-in.
	gopool.Go(func() {
		err := errors.Join(service.NotifyAccountSecurityChange(lang, previous, i18n.MsgSecurityEventEmailChanged),
			service.NotifyAccountSecurityChange(lang, email, i18n.MsgSecurityEventEmailConfirmed))
		if err != nil {
			common.SysError(common.LogText("sign-in email code: could not send the security notice to user %d: %v", userID, err))
		}
	})
}

// trustLoginBrowser spares this browser the next codes of the account. Without
// it the user only gets another code, so an error does not end the sign-in.
func trustLoginBrowser(c *gin.Context, userID int, authVersion int64, email string) {
	if err := service.TrustLoginBrowser(c, userID, authVersion, email); err != nil {
		logger.LogError(c.Request.Context(), common.LogText("sign-in email code: could not remember the browser of user %d: %v", userID, err))
	}
}

func writeLoginEmailCodeExpired(c *gin.Context, attemptsLeft int) {
	common.ApiErrorStatus(c, http.StatusOK, common.NewMessage(service.ErrLoginEmailCodeExpired.Error()),
		gin.H{"code": loginEmailCodeInvalidCode, "data": gin.H{"attempts_left": attemptsLeft}})
}

func writeLoginEmailLimit(c *gin.Context, waitSeconds int64) {
	message := common.NewMessage("Too many sign-in codes were requested. Please try again in {{minutes}} minutes.", map[string]any{"minutes": (waitSeconds + 59) / 60})
	if waitSeconds > 2*60*60 {
		message = common.NewMessage("Too many sign-in codes were requested. Please try again in {{hours}} hours.", map[string]any{"hours": (waitSeconds + 3599) / 3600})
	}
	common.ApiErrorStatus(c, http.StatusOK, message, gin.H{"code": loginEmailLimitCode, "data": gin.H{"retry_after": waitSeconds}})
}

// writeLoginEmailError answers a refusal of the email step. login is nil only
// when the step itself could not be read.
func writeLoginEmailError(c *gin.Context, login *service.LoginEmailVerification, err error) {
	switch {
	case errors.Is(err, service.ErrLoginEmailRequired):
		common.ApiErrorStatus(c, http.StatusOK, common.NewMessage(service.ErrLoginEmailRequired.Error()), gin.H{"code": loginEmailRequiredCode, "data": login.Method()})
	case errors.Is(err, service.ErrLoginEmailEnded):
		common.ApiErrorStatus(c, http.StatusOK, common.NewMessage(service.ErrLoginEmailEnded.Error()), gin.H{"code": "AUTH_FLOW_INVALID"})
	case errors.Is(err, model.ErrEmailAlreadyTaken):
		common.ApiErrorStatus(c, http.StatusOK, common.NewMessage("This mailbox belongs to another account. Sign in with that account, use another address, or contact the administrator."), gin.H{"code": "EMAIL_ALREADY_TAKEN"})
	case errors.Is(err, service.ErrLoginEmailDelivery):
		common.ApiErrorStatus(c, http.StatusOK, common.NewMessage(service.ErrLoginEmailDelivery.Error()), gin.H{"code": loginEmailSendFailedCode})
	case errors.Is(err, service.ErrLoginEmailWait):
		wait := max(login.ResendWait(), 1)
		common.ApiErrorStatus(c, http.StatusOK, common.NewMessage("Please wait {{seconds}} seconds before requesting another verification code.", map[string]any{"seconds": wait}),
			gin.H{"code": loginEmailWaitCode, "data": gin.H{"retry_after": wait}})
	case errors.Is(err, model.ErrLoginEmailChanged):
		account, readErr := model.GetUserById(login.Account.Id, false)
		if readErr != nil {
			writeSecurityOperationError(c, readErr)
			return
		}
		common.ApiErrorStatus(c, http.StatusOK, common.NewMessage("The email address of this account has changed. Request a new code."),
			gin.H{"code": loginEmailChangedCode, "data": service.LoginEmailMethod(account, false)})
	default:
		writeSecurityOperationError(c, err)
	}
}

// recordLoginEmailAudit writes a row of the email step, with the first step of
// the sign-in as its login method. Codes and flow tokens never enter it.
func recordLoginEmailAudit(c *gin.Context, login *service.LoginEmailVerification, action string, params map[string]any, success bool) {
	params["method"] = login.LoginMethod()
	recordAuthGuardAudit(c, login.Account, action, params, model.AuditOther{LoginMethod: login.LoginMethod(), UserAgent: c.Request.UserAgent()}, success)
}

// --- Settings ---

// sendLoginEmailTest mails the acting administrator, to prove that sign-in
// codes can be delivered. Its errors are messages for the settings page.
func sendLoginEmailTest(c *gin.Context) error {
	if !common.MailServiceConfigured() {
		return common.NewMessage("No mail service is set up. Without one nobody could sign in with an email code.")
	}
	account, err := model.GetUserById(c.GetInt("id"), false)
	if err != nil {
		return err
	}
	email := model.NormalizeEmail(account.Email)
	if email == "" {
		return common.NewMessage("Add an email address to your own account first: a test email is sent to it.")
	}
	lang, names := service.AccountMailLanguage(c, account.Id), map[string]any{"SystemName": common.SystemName}
	if err := common.SendEmail(i18n.Translate(lang, i18n.MsgEmailLoginCodeTestSubject, names), email,
		fmt.Sprintf("<p>%s</p>", i18n.Translate(lang, i18n.MsgEmailLoginCodeTest, names))); err != nil {
		return common.NewMessage("The test email to {{email}} could not be sent: {{error}}", map[string]any{"email": email, "error": err.Error()})
	}
	return nil
}

// checkLoginEmailCodeSwitch keeps the email step off unless a test email went
// out for this request: with broken mail, everybody without two-factor
// authentication or a Passkey would be locked out by one click. values are the
// settings of the request.
func checkLoginEmailCodeSwitch(c *gin.Context, values map[string]string) error {
	// The database, not this node's copy: another node may have turned it off.
	stored, err := model.GetStoredOptionValue(operation_setting.LoginEmailCodeEnabledKey)
	if err != nil || stored == "true" {
		return err
	}
	if len(changedMailOptions(values)) > 0 {
		return common.NewMessage("Save the mail settings first, then turn on the email code at sign-in.")
	}
	return sendLoginEmailTest(c)
}

// changedMailOptions lists the mail service settings that values would change.
func changedMailOptions(values map[string]string) []string {
	common.OptionMapRWMutex.RLock()
	defer common.OptionMapRWMutex.RUnlock()
	return slices.DeleteFunc(slices.Clone(mailServiceOptionKeys), func(key string) bool {
		value, ok := values[key]
		return !ok || value == common.OptionMap[key]
	})
}

// keepWorkingMailOptions tests mail settings that were saved a moment ago while
// sign-in depends on them, and puts the previous settings of the request back
// when they cannot send.
func keepWorkingMailOptions(c *gin.Context, previous map[string]string) error {
	err := sendLoginEmailTest(c)
	if err == nil {
		return nil
	}
	if restoreErr := model.UpdateOptionsBulk(previous); restoreErr != nil {
		logger.LogError(c.Request.Context(), common.LogText("sign-in email code: mail settings that cannot send were saved and could not be put back: %v", restoreErr))
		return err
	}
	return common.NewMessage("Sign-in asks for an email code, so mail settings are only kept when a test email can be sent. The previous settings are back. {{error}}", map[string]any{"error": err.Error()})
}
