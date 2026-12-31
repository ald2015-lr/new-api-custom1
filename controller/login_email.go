package controller

import (
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"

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
	if sent == nil {
		slot.Release(ctx)
		writeLoginEmailError(c, login, err)
		if errors.Is(err, service.ErrLoginEmailDelivery) {
			logger.LogError(ctx, common.LogText("sign-in email code: the mail to user %d could not be sent: %v", userID, err))
			recordLoginEmailAudit(c, login, "user.login_email_code", map[string]any{"email": email, "outcome": "send_failed"}, false)
		}
		return
	}
	// The mail is out: it counts and has its audit row, even if the step ended
	// or changed while it was on its way.
	params := map[string]any{"email": email, "outcome": "sent"}
	if sent.Unconfirmed {
		params["outcome"] = "unconfirmed"
	}
	if err != nil {
		writeLoginEmailError(c, login, err)
		params["code_unusable"] = true
	} else {
		common.ApiSuccess(c, sent)
	}
	recordLoginEmailAudit(c, login, "user.login_email_code", params, true)
}

// VerifyLoginEmailCode finishes a sign-in with the code from the email, or asks
// for another address when the site refuses the one the code proved. It has a
// route of its own, and with it a rate limit of its own.
func VerifyLoginEmailCode(c *gin.Context) {
	var request struct {
		FlowToken string `json:"flow_token"`
		Code      string `json:"code"`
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
	attemptsLeft, err := login.CheckCode(request.Code)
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

// Machine codes of a save that waits for the code of a test email (also read by
// the web).
const (
	mailTestCodeRequired = "MAIL_TEST_CODE_REQUIRED"
	mailTestCodeInvalid  = "MAIL_TEST_CODE_INVALID"
)

// MailTestConfirmation comes with the save that is repeated with the code of
// the test email.
type MailTestConfirmation struct {
	FlowToken string `json:"flow_token"`
	Code      string `json:"code"`
}

// loginEmailSettingsMutex holds the settings that sign-ins with a code depend on
// still between their check and the save.
var loginEmailSettingsMutex sync.Mutex

// loginEmailSettingKeys are those settings: the switch, mail delivery, and
// which addresses accounts may have.
var loginEmailSettingKeys = slices.Concat([]string{operation_setting.LoginEmailCodeEnabledKey}, common.MailOptionKeys, service.AccountEmailPolicyOptionKeys)

// checkLoginEmailSettings keeps the settings of a request from locking people
// out of an email step that is on, or that the request turns on: broken mail
// would stop everybody without two-factor authentication or a Passkey, and so
// would rules that no address meets. New mail settings are tried before they
// are saved, so none that fail are ever in force. When ok is false the request
// has been answered and nothing may be saved. release gives up
// loginEmailSettingsMutex, which the caller holds: a test email can take as long
// as a dead mail server lets it, nothing is saved after it, and meanwhile the
// switch must be possible to turn off.
func checkLoginEmailSettings(c *gin.Context, values map[string]string, confirmation *MailTestConfirmation, release func()) (ok bool) {
	// First: nobody should have to enter a code for values that cannot be saved.
	if err := model.ValidateOptions(values); err != nil {
		common.ApiError(c, err)
		return false
	}
	// The database, not this node's copy: another node may have saved a moment
	// ago.
	stored, err := model.GetStoredOptionValues(loginEmailSettingKeys...)
	if err != nil {
		common.ApiError(c, err)
		return false
	}
	wasOn := stored[operation_setting.LoginEmailCodeEnabledKey] == "true"
	if value, changed := values[operation_setting.LoginEmailCodeEnabledKey]; changed && value != "true" || !changed && !wasOn {
		return true
	}
	savedPolicy, savedMail := service.CurrentAccountEmailPolicy().With(stored), common.CurrentMailSettings().With(stored)
	policy, mail := savedPolicy.With(values), savedMail.With(values)
	newPolicy, newMail := !wasOn || !reflect.DeepEqual(policy, savedPolicy), !wasOn || mail != savedMail
	if !newPolicy && !newMail {
		return true
	}
	account, err := model.GetUserById(c.GetInt("id"), false)
	if err != nil {
		common.ApiError(c, err)
		return false
	}
	if newPolicy {
		if err := checkLoginEmailPolicy(account, policy); err != nil {
			common.ApiError(c, err)
			return false
		}
	}
	if !newMail {
		return true
	}
	unsaved := []string{}
	for _, key := range common.MailOptionKeys {
		if value, ok := values[key]; ok && value != stored[key] {
			unsaved = append(unsaved, key)
		}
	}
	return confirmMailSettings(c, account, mail, unsaved, wasOn, confirmation, release)
}

// checkLoginEmailPolicy refuses rules that accept no address, and rules that
// would make the acting administrator replace his own address at the next
// sign-in: with a mistyped domain he could not, and nobody else could either.
func checkLoginEmailPolicy(account *model.User, policy service.AccountEmailPolicy) error {
	if policy.AcceptsNothing() {
		return common.NewMessage("The email domain restriction is on, but the list of allowed domains is empty, so nobody could add an address at sign-in. Enter the allowed domains, or turn the restriction off.")
	}
	if policy.Refuses(account.Email) == "" {
		return nil
	}
	state, err := model.GetUserVerificationState(account.Id)
	if err != nil {
		return err
	}
	if state.HasTwoFA || state.HasPasskey {
		return nil // no email step at his sign-in
	}
	return common.NewMessage("These email rules do not accept your own address {{email}}, so you could lock yourself out. Check the allowed domains and rules, change your address first, or set up two-factor authentication or a passkey.", map[string]any{"email": account.Email})
}

// confirmMailSettings lets mail settings pass that come with the code of a test
// email that was sent with them. Otherwise it sends that email, to the address
// of the acting administrator, and answers the request. unsaved are the options
// of mail that only this request has.
func confirmMailSettings(c *gin.Context, account *model.User, mail common.MailSettings, unsaved []string, isOn bool, confirmation *MailTestConfirmation, release func()) (ok bool) {
	if confirmation != nil {
		err := service.FinishMailTest(account, mail, confirmation.FlowToken, confirmation.Code)
		switch {
		case err == nil:
			return true
		case errors.Is(err, service.ErrMailTestCodeInvalid):
			common.ApiErrorStatus(c, http.StatusOK, common.NewMessage("The code is incorrect. Enter the code from the newest test email."), gin.H{"code": mailTestCodeInvalid})
		case errors.Is(err, service.ErrMailTestInvalid):
			common.ApiErrorT(c, service.ErrMailTestInvalid.Error())
		default:
			common.ApiError(c, err)
		}
		return false
	}
	if !mail.Configured() {
		common.ApiErrorT(c, "No mail service is set up. Without one nobody could sign in with an email code.")
		return false
	}
	if model.NormalizeEmail(account.Email) == "" {
		common.ApiErrorT(c, "Add an email address to your own account first: a test email is sent to it.")
		return false
	}
	release()
	test, err := service.StartMailTest(account, mail, service.AccountMailLanguage(c, account.Id))
	if len(unsaved) > 0 {
		// They have been used now, although they are not saved: the account and
		// token of the mail service went to the server that they name.
		tried := map[string]any{"key": strings.Join(unsaved, ", ")}
		if err == nil {
			recordManageAuditRow(c, 0, "option.mail_test", tried)
		} else {
			recordManageAuditFailure(c, 0, "option.mail_test", tried, http.StatusOK)
		}
	}
	if err != nil {
		params := map[string]any{"email": account.Email, "error": common.PublicError(err).Error()}
		if isOn {
			common.ApiErrorT(c, "While sign-in asks for an email code, mail settings are only saved after a test. The test email to {{email}} could not be sent: {{error}}", params)
		} else {
			common.ApiErrorT(c, "The test email to {{email}} could not be sent: {{error}}", params)
		}
		return false
	}
	common.ApiErrorStatus(c, http.StatusOK, common.NewMessage("A test email with a code was sent to {{email}}. Enter the code to save the change.", map[string]any{"email": test.Email}),
		gin.H{"code": mailTestCodeRequired, "data": test})
	return false
}
