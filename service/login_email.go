package service

import (
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// The email step of a sign-in (common.LoginEmailCodeEnabled). A right first
// step (password or third-party account) of an account without two-factor
// authentication and Passkey starts a login verification flow like that of the
// other second steps. Its payload, in the database, also holds the hash of the
// last code sent, where it went and how often a code was tried, so any server
// can send, check and finish. Every change of it is a compare and swap
// (model.UpdateAuthFlowPayload): of parallel requests, one by one, each sees
// what the one before it left.
const (
	// loginEmailFlowTTL is the time for the whole step, with new codes and a
	// corrected address; a code itself is valid for model.EmailBindingTTL.
	loginEmailFlowTTL = 30 * time.Minute
	// loginEmailMaxAttempts wrong codes end the flow, however many codes were
	// sent in it.
	loginEmailMaxAttempts = 5
	// loginEmailMinTime is what has to be left of the step for another code: the
	// mail takes some of it, and somebody has to type the code.
	loginEmailMinTime = time.Minute
)

var (
	ErrLoginEmailRequired    = errors.New("Enter your email address to receive a sign-in code.")
	ErrLoginEmailWait        = errors.New("a sign-in code was sent a moment ago")
	ErrLoginEmailDelivery    = errors.New("The sign-in code could not be sent. Please try again in a moment. If it keeps failing, contact the administrator.")
	ErrLoginEmailEnded       = errors.New("The email address of this account has changed. Please sign in again.")
	ErrLoginEmailCodeInvalid = errors.New("the sign-in code is wrong")
	ErrLoginEmailCodeExpired = errors.New("The sign-in code has expired or was replaced by a newer one. Request a new code.")
)

type loginEmailPayload struct {
	loginFlowPayload
	EmailCode *loginEmailCode `json:"email_code"`
}

type loginEmailCode struct {
	// Account is the address the account has, "" while it has none. Any later
	// change of it, by an administrator for example, ends the flow.
	Account string `json:"account,omitempty"`
	// Proved: a code to Account was right, but the rules of the site refuse that
	// address, so the sign-in goes on with another one that replaces it. Only a
	// right code sets it (requireAnotherAddress).
	Proved bool `json:"proved,omitempty"`
	// Email is where the last code went.
	Email string `json:"email,omitempty"`
	// New: the user typed it, a right code writes it to the account.
	New       bool   `json:"new,omitempty"`
	Hash      string `json:"hash,omitempty"`
	ExpiresAt int64  `json:"expires_at,omitempty"`
	ResendAt  int64  `json:"resend_at,omitempty"`
	Attempts  int    `json:"attempts,omitempty"`
}

// LoginEmailVerification is server-owned state of an email step, read from its
// flow; a request never states the account.
type LoginEmailVerification struct {
	Account   *model.User // without credentials
	token     string
	expiresAt time.Time // of the flow
	payload   loginEmailPayload
}

// StartLoginEmailVerification starts the email step for an account that
// StartLoginVerification asked no second step of. No mail is sent here.
func StartLoginEmailVerification(account *model.User, loginMethod string) (*LoginChallenge, error) {
	payload, err := common.Marshal(loginEmailPayload{
		loginFlowPayload: loginFlowPayload{AuthVersion: account.AuthVersion, LoginMethod: loginMethod},
		EmailCode:        &loginEmailCode{Account: model.NormalizeEmail(account.Email)},
	})
	if err != nil {
		return nil, err
	}
	expiresAt := time.Now().Add(loginEmailFlowTTL)
	token, _, err := model.CreateAuthFlow(model.AuthFlowCreate{
		Purpose: model.AuthFlowPurposeLoginVerification, UserId: account.Id,
		Payload: string(payload), ExpiresAt: expiresAt,
	})
	if err != nil {
		return nil, err
	}
	return &LoginChallenge{RequireVerification: true, FlowToken: token, ExpiresAt: expiresAt.Unix(),
		Methods: []VerificationMethodOption{LoginEmailMethod(account, false)}}, nil
}

// LoginEmailMethod is the email method as the sign-in page gets it: where the
// code goes, or that the user has to type an address. proved says that a code
// already proved the address the account has, which the site refuses.
func LoginEmailMethod(account *model.User, proved bool) VerificationMethodOption {
	option := VerificationMethodOption{Method: VerificationMethodEmail, Available: true}
	email := model.NormalizeEmail(account.Email)
	if reason := RefusedAccountEmail(email); reason != "" || proved {
		option.EmailChangeRequired, option.EmailChangeReason = true, reason
	}
	if email != "" && !proved {
		option.Email = common.MaskEmailMiddle(email)
		return option
	}
	option.EmailRequired, option.EmailRules = true, CurrentAccountEmailRules()
	return option
}

// RequireLoginEmailVerification reads the email step of a flow. A flow of
// another kind, an account that changed its password or was disabled, and one
// that got a stronger second step meanwhile all have to sign in again. So does
// one whose address is no longer the one of the flow (ErrLoginEmailEnded).
func RequireLoginEmailVerification(token string) (*LoginEmailVerification, error) {
	flow, err := model.GetAuthFlow(token, model.AuthFlowMatch{Purpose: model.AuthFlowPurposeLoginVerification})
	if err != nil {
		return nil, err
	}
	login := &LoginEmailVerification{token: token, expiresAt: flow.ExpiresAt}
	if common.UnmarshalJsonStr(flow.Payload, &login.payload) != nil || login.payload.EmailCode == nil || login.payload.AuthVersion <= 0 || login.payload.LoginMethod == "" {
		return nil, model.ErrAuthFlowInvalid
	}
	state, err := model.GetUserVerificationState(flow.UserId)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, model.ErrAuthFlowInvalid
	}
	if err != nil {
		return nil, err
	}
	if err := login.requireState(state); err != nil {
		return nil, err
	}
	if login.Account, err = model.GetUserById(flow.UserId, false); err != nil {
		return nil, err
	}
	if bound := login.payload.EmailCode.Account; bound != "" && bound != model.NormalizeEmail(login.Account.Email) {
		return nil, ErrLoginEmailEnded
	}
	return login, nil
}

func (login *LoginEmailVerification) requireState(state *model.UserVerificationState) error {
	if state.Status != common.UserStatusEnabled || state.AuthVersion != login.payload.AuthVersion || state.HasTwoFA || state.HasPasskey {
		return model.ErrAuthFlowInvalid
	}
	return nil
}

// LoginMethod is the first step of the sign-in, for example "password".
func (login *LoginEmailVerification) LoginMethod() string {
	return login.payload.LoginMethod
}

// Method is the state of the step as the sign-in page gets it.
func (login *LoginEmailVerification) Method() VerificationMethodOption {
	return LoginEmailMethod(login.Account, login.payload.EmailCode.Proved)
}

// ResendWait is how many seconds the next code has to wait.
func (login *LoginEmailVerification) ResendWait() int64 {
	return max(0, login.payload.EmailCode.ResendAt-time.Now().Unix())
}

// Address returns where the code goes: the account's own address, whatever the
// request says, or the typed one when the account has none or has proved one
// that the site refuses (isNew).
func (login *LoginEmailVerification) Address(typed string) (email string, isNew bool, err error) {
	if email := model.NormalizeEmail(login.Account.Email); email != "" && !login.payload.EmailCode.Proved {
		return email, false, nil
	}
	if strings.TrimSpace(typed) == "" {
		return "", true, ErrLoginEmailRequired
	}
	email, err = ValidateAccountEmail(typed)
	return email, true, err
}

// update applies change to the stored state of the code. change sees the state
// as it is stored at that moment, which login has afterwards too, and may run
// several times. It must change nothing when it returns an error.
func (login *LoginEmailVerification) update(change func(code *loginEmailCode) error) error {
	match := model.AuthFlowMatch{Purpose: model.AuthFlowPurposeLoginVerification, UserId: login.Account.Id}
	// Each lost round means that another request changed the state, which only
	// loginEmailMaxAttempts tries and a code a minute can do.
	for range 4 * loginEmailMaxAttempts {
		flow, err := model.GetAuthFlow(login.token, match)
		if err != nil {
			return err
		}
		var payload loginEmailPayload
		if common.UnmarshalJsonStr(flow.Payload, &payload) != nil || payload.EmailCode == nil {
			return model.ErrAuthFlowInvalid
		}
		login.payload = payload
		if err := change(payload.EmailCode); err != nil {
			return err
		}
		encoded, err := common.Marshal(payload)
		if err != nil {
			return err
		}
		changed, err := model.UpdateAuthFlowPayload(login.token, match, flow.Payload, string(encoded))
		if err != nil || changed {
			return err
		}
	}
	return model.ErrAuthFlowInvalid
}

// LoginEmailSent is the answer to a sent code. Email is masked, except for an
// address the user typed: a typing error in it has to be visible.
type LoginEmailSent struct {
	Email     string `json:"email"`
	ExpiresAt int64  `json:"expires_at"`
	ResendAt  int64  `json:"resend_at"`
	// Unconfirmed: the mail service took the mail, but its answer got lost or
	// came too late. If the mail arrives, its code works.
	Unconfirmed bool `json:"unconfirmed,omitempty"`
}

// SendCode mails a new code to the address that Address returned; it replaces
// the one before it. The code is stored only once the mail is out: a code that
// was never sent must not be there to be guessed, or failing mail would give
// away five guesses per sign-in without a limit. After ErrLoginEmailDelivery
// an earlier code still works and the next one need not wait. Whenever the mail
// may have left, the result is not nil, also together with an error (the step
// ended or changed meanwhile): the mail counts then.
func (login *LoginEmailVerification) SendCode(email string, isNew bool, lang string) (*LoginEmailSent, error) {
	codes, err := generateEmailBindingCodes(false)
	if err != nil {
		return nil, err
	}
	// Taken before the mail, so that parallel requests send one.
	now := time.Now()
	if login.expiresAt.Sub(now) < loginEmailMinTime {
		return nil, model.ErrAuthFlowExpired
	}
	reserved := now.Add(model.EmailBindingResendDelay).Unix()
	if err := login.update(func(code *loginEmailCode) error {
		if code.Attempts >= loginEmailMaxAttempts {
			return model.ErrAuthFlowInvalid
		}
		if code.ResendAt > now.Unix() {
			return ErrLoginEmailWait
		}
		code.ResendAt = reserved
		return nil
	}); err != nil {
		return nil, err
	}
	sent := &LoginEmailSent{Email: email}
	if !isNew {
		sent.Email = common.MaskEmailMiddle(email)
	}
	if err := login.mailCode(email, isNew, codes.New, lang); err != nil {
		var unconfirmed *common.MailUnconfirmedError
		if !errors.As(err, &unconfirmed) {
			login.repair(func(code *loginEmailCode) {
				if code.ResendAt == reserved {
					code.ResendAt = 0
				}
			})
			return nil, fmt.Errorf("%w (%w)", ErrLoginEmailDelivery, err)
		}
		sent.Unconfirmed = true
		common.SysError(common.LogText("sign-in email code: the mail service did not confirm the mail to user %d, which may arrive all the same: %v", login.Account.Id, err))
	}
	now = time.Now()
	if err := login.update(func(code *loginEmailCode) error {
		if code.Attempts >= loginEmailMaxAttempts {
			return model.ErrAuthFlowInvalid
		}
		if !isNew {
			if code.Proved {
				// Proved while this mail was on its way: the step needs a new
				// address now, and codes to the old one are over.
				return ErrLoginEmailRequired
			}
			code.Account = email
		} else if code.Account != "" && !code.Proved {
			// The account got an address while this mail was on its way. A typed
			// one may replace it only after a code to it.
			return model.ErrLoginEmailChanged
		}
		code.Email, code.New, code.Hash = email, isNew, codes.NewHash
		code.ExpiresAt = min(now.Add(model.EmailBindingTTL).Unix(), login.expiresAt.Unix())
		code.ResendAt = now.Add(model.EmailBindingResendDelay).Unix()
		return nil
	}); err != nil {
		return sent, err
	}
	sent.ExpiresAt, sent.ResendAt = login.payload.EmailCode.ExpiresAt, login.payload.EmailCode.ResendAt
	return sent, nil
}

func (login *LoginEmailVerification) mailCode(email string, isNew bool, code, lang string) error {
	names := map[string]any{"SystemName": common.SystemName, "Username": html.EscapeString(login.Account.Username)}
	intro, advice := i18n.MsgEmailLoginCodeIntroLinked, i18n.MsgEmailLoginCodeAdviceLinked
	switch {
	case login.payload.EmailCode.Proved:
		intro, advice = i18n.MsgEmailLoginCodeIntroReplace, i18n.MsgEmailLoginCodeAdviceAdd
	case isNew:
		intro, advice = i18n.MsgEmailLoginCodeIntroAdd, i18n.MsgEmailLoginCodeAdviceAdd
	case login.payload.LoginMethod == VerificationMethodPassword:
		intro, advice = i18n.MsgEmailLoginCodeIntro, i18n.MsgEmailLoginCodeAdvice
	}
	content := fmt.Sprintf("<p>%s</p><p>%s</p><p>%s</p><p>%s</p>",
		i18n.Translate(lang, intro, names),
		i18n.Translate(lang, i18n.MsgEmailBindingCode, map[string]any{"Code": code}),
		i18n.Translate(lang, i18n.MsgEmailLoginCodeValidity, map[string]any{"Minutes": int(model.EmailBindingTTL / time.Minute)}),
		i18n.Translate(lang, advice))
	return common.SendEmail(i18n.Translate(lang, i18n.MsgEmailLoginCodeSubject, names), email, content)
}

// repair changes the state after a step that failed, whose answer stays the
// same whether this works or not: the user waits a little longer at worst.
func (login *LoginEmailVerification) repair(change func(code *loginEmailCode)) {
	err := login.update(func(code *loginEmailCode) error {
		before := *code
		if change(code); *code == before {
			return model.ErrAuthFlowInvalid // nothing to store
		}
		return nil
	})
	if err != nil && !errors.Is(err, model.ErrAuthFlowInvalid) && !errors.Is(err, model.ErrAuthFlowExpired) && !errors.Is(err, model.ErrAuthFlowConsumed) {
		common.SysError(common.LogText("sign-in email code: could not end the wait for a new code of user %d: %v", login.Account.Id, err))
	}
}

// CheckCode spends one attempt and compares the code. The attempt is stored
// before the comparison, so parallel requests on any number of servers never
// compare more than loginEmailMaxAttempts codes in one flow. attemptsLeft is
// what a wrong code leaves; at 0 the flow has ended.
func (login *LoginEmailVerification) CheckCode(typed string) (attemptsLeft int, err error) {
	left := func() int { return loginEmailMaxAttempts - login.payload.EmailCode.Attempts }
	typed, formatErr := common.ValidateNumericCode(strings.TrimSpace(typed))
	if formatErr != nil {
		// Not a code: it tells nothing about the right one and costs nothing.
		return left(), ErrLoginEmailCodeInvalid
	}
	now := time.Now().Unix()
	if err := login.update(func(code *loginEmailCode) error {
		if code.Attempts >= loginEmailMaxAttempts {
			return model.ErrAuthFlowInvalid
		}
		if code.Proved && code.Email == "" {
			// The code of the old address again, after an answer that got lost.
			return ErrLoginEmailRequired
		}
		if code.Hash == "" || code.ExpiresAt <= now {
			return ErrLoginEmailCodeExpired
		}
		code.Attempts++
		return nil
	}); err != nil {
		return left(), err
	}
	if !common.ValidatePasswordAndHash(typed, login.payload.EmailCode.Hash) {
		return left(), ErrLoginEmailCodeInvalid
	}
	return left(), nil
}

// LoginEmailResult is what a right code led to.
type LoginEmailResult struct {
	// Challenge, instead of Bundle: the code proved the address of the account,
	// but the site refuses that address, so the sign-in goes on with another.
	Challenge *LoginChallenge
	Bundle    *AuthBundle
	// Email is the address of the account now. Written: it is new, and
	// Previous is the one it replaced, "" if the account had none.
	Email    string
	Written  bool
	Previous string
}

// Complete goes on after CheckCode accepted the code. To the address of the
// account, which the site refuses, it only opens the way to another one.
// Otherwise it creates the session: the flow is consumed, a new address written
// and the session stored in one transaction, which also requires that the code
// is still the last one sent and that the account still has the address it had
// (or none). When the address is the reason for the refusal, the code is spent
// and a new one need not wait. Written is reported with an error too.
func (login *LoginEmailVerification) Complete(ip, userAgent string) (*LoginEmailResult, error) {
	code := *login.payload.EmailCode
	result := &LoginEmailResult{Email: code.Email}
	newEmail := ""
	if code.New {
		// The email policy may have changed since the code was sent.
		var err error
		if newEmail, err = ValidateAccountEmail(code.Email); err != nil {
			return result, err
		}
	} else if RefusedAccountEmail(code.Email) != "" {
		var err error
		result.Challenge, err = login.requireAnotherAddress(code)
		return result, err
	}
	session, refreshSecret, err := newLoginSession(login.Account.Id, login.payload.AuthVersion, login.payload.LoginMethod, ip, userAgent)
	if err != nil {
		return result, err
	}
	err = model.RepeatFailedWrite(func() error {
		return model.CreateUserSessionFromLoginFlow(login.token, session, newEmail, func(tx *gorm.DB, flow *model.AuthFlow, state *model.UserVerificationState) error {
			var stored loginEmailPayload
			if common.UnmarshalJsonStr(flow.Payload, &stored) != nil || stored.EmailCode == nil || stored.loginFlowPayload != login.payload.loginFlowPayload {
				return model.ErrAuthFlowInvalid
			}
			if stored.EmailCode.Hash != code.Hash {
				return ErrLoginEmailCodeExpired
			}
			if err := login.requireState(state); err != nil {
				return err
			}
			var err error
			result.Written, err = model.ConfirmLoginEmailWithTx(tx, state.UserID, code.Email, code.Account)
			return err
		})
	})
	if err != nil {
		result.Written = false // rolled back
		if errors.Is(err, model.ErrLoginEmailChanged) && code.Account != "" {
			return result, ErrLoginEmailEnded
		}
		if errors.Is(err, model.ErrLoginEmailChanged) || errors.Is(err, model.ErrEmailAlreadyTaken) {
			login.repair(func(stored *loginEmailCode) {
				if stored.Hash == code.Hash {
					stored.Hash, stored.ResendAt = "", 0
				}
			})
		}
		return result, err
	}
	if result.Written {
		result.Previous = code.Account
	}
	if result.Bundle, err = issueAuthBundle(session, session.SID+"."+refreshSecret, true); err != nil {
		_, _ = model.RevokeUserSession(session.UserID, session.SID, "token_issue_failed")
	}
	return result, err
}

// requireAnotherAddress turns the step of an account with a refused address, on
// the right code to that address, into the step that replaces it. It is the
// only way there. The new address has its own attempts and its first mail need
// not wait; the mail limits of the account count both.
func (login *LoginEmailVerification) requireAnotherAddress(right loginEmailCode) (*LoginChallenge, error) {
	if err := login.update(func(code *loginEmailCode) error {
		if code.Proved || code.New || code.Hash != right.Hash || code.Account != right.Email {
			return ErrLoginEmailCodeExpired
		}
		*code = loginEmailCode{Account: code.Account, Proved: true}
		return nil
	}); err != nil {
		return nil, err
	}
	return &LoginChallenge{RequireVerification: true, FlowToken: login.token, ExpiresAt: login.expiresAt.Unix(),
		Methods: []VerificationMethodOption{login.Method()}}, nil
}

// --- Trusted browsers ---

// A browser that finished a sign-in with a code gets a random token in a cookie
// of its own per account. The server keeps the token's hash with the account,
// its auth version (which every password change raises) and the address the code
// went to. Within the configured minutes of the code the token stands in for a
// new code: only in that browser, only for that account, and only while the
// password and the address are the same. Neither the IP address nor an earlier
// sign-in of the account elsewhere counts.
const loginTrustCookiePrefix = "new_api_login_trust_"

// loginTrustCookiePaths are where a first sign-in step can end: the password
// routes and the third-party callbacks.
var loginTrustCookiePaths = []string{"/api/user/login", "/api/oauth"}

type loginTrustPayload struct {
	AuthVersion int64  `json:"auth_version"`
	Email       string `json:"email"`
}

func loginTrustDuration() time.Duration {
	return time.Duration(min(max(common.LoginEmailCodeTrustMinutes, 0), operation_setting.LoginEmailCodeTrustMaxMinutes)) * time.Minute
}

// TrustLoginBrowser gives the browser of a request that proved, with a code,
// that it can read the mail of the address, the cookie that spares it the next
// codes. It does nothing while the email step is off or always asks.
func TrustLoginBrowser(c *gin.Context, userID int, authVersion int64, email string) error {
	duration := loginTrustDuration()
	email = model.NormalizeEmail(email)
	if !common.LoginEmailCodeEnabled || duration <= 0 || email == "" {
		return nil
	}
	payload, err := common.Marshal(loginTrustPayload{AuthVersion: authVersion, Email: email})
	if err != nil {
		return err
	}
	expiresAt := time.Now().Add(duration)
	token, _, err := model.CreateAuthFlow(model.AuthFlowCreate{
		Purpose: model.AuthFlowPurposeLoginEmailTrust, UserId: userID, Payload: string(payload), ExpiresAt: expiresAt,
	})
	if err != nil {
		return err
	}
	for _, path := range loginTrustCookiePaths {
		http.SetCookie(c.Writer, &http.Cookie{
			Name:     loginTrustCookiePrefix + strconv.Itoa(userID),
			Value:    token,
			Path:     path,
			MaxAge:   int(duration / time.Second),
			Expires:  expiresAt,
			HttpOnly: true,
			Secure:   common.SessionCookieSecure,
			SameSite: http.SameSiteStrictMode,
		})
	}
	return nil
}

// LoginBrowserTrusted reports whether the browser of the request finished a
// sign-in to the account with a code within the minutes set now. Use does not
// extend the time. An address that the rules of the site refuse by now has to be
// replaced, trusted or not.
func LoginBrowserTrusted(c *gin.Context, account *model.User) (bool, error) {
	token, err := c.Cookie(loginTrustCookiePrefix + strconv.Itoa(account.Id))
	if err != nil || token == "" || RefusedAccountEmail(account.Email) != "" {
		return false, nil
	}
	flow, err := model.GetAuthFlow(token, model.AuthFlowMatch{Purpose: model.AuthFlowPurposeLoginEmailTrust, UserId: account.Id})
	if errors.Is(err, model.ErrAuthFlowInvalid) || errors.Is(err, model.ErrAuthFlowExpired) || errors.Is(err, model.ErrAuthFlowConsumed) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var payload loginTrustPayload
	if common.UnmarshalJsonStr(flow.Payload, &payload) != nil {
		return false, nil
	}
	return payload.Email != "" && payload.Email == model.NormalizeEmail(account.Email) && payload.AuthVersion == account.AuthVersion &&
		flow.CreatedAt.Add(loginTrustDuration()).After(time.Now()), nil
}

// --- Test of mail settings ---

// While sign-ins need a code by mail, mail settings are saved only by an
// administrator who read a mail sent with them. That a mail service accepted
// the mail does not say that it arrives: the address of the administrator may
// be mistyped or no longer read, or the sender refused later on.

var (
	ErrMailTestCodeInvalid = errors.New("the code of the test email is wrong")
	ErrMailTestInvalid     = errors.New("This test email is no longer valid. Save again to get a new one.")
)

type mailTestPayload struct {
	Hash   string `json:"hash"`
	Digest string `json:"digest"`
}

// MailTest is a test mail that waits for its code.
type MailTest struct {
	FlowToken string `json:"flow_token"`
	Email     string `json:"email"`
	ExpiresAt int64  `json:"expires_at"`
}

// mailTestDigest identifies what a test proves: these settings and this
// receiver.
func mailTestDigest(settings common.MailSettings, email string) (string, error) {
	encoded, err := common.Marshal([]any{settings, email})
	return hex.EncodeToString(common.Sha256Raw(encoded)), err
}

// StartMailTest mails a code to the administrator, with settings that need not
// be saved yet. The error is that of the mail service.
func StartMailTest(account *model.User, settings common.MailSettings, lang string) (*MailTest, error) {
	email := model.NormalizeEmail(account.Email)
	digest, err := mailTestDigest(settings, email)
	if err != nil {
		return nil, err
	}
	codes, err := generateEmailBindingCodes(false)
	if err != nil {
		return nil, err
	}
	names := map[string]any{"SystemName": common.SystemName}
	content := fmt.Sprintf("<p>%s</p><p>%s</p><p>%s</p>",
		i18n.Translate(lang, i18n.MsgEmailLoginCodeTest, names),
		i18n.Translate(lang, i18n.MsgEmailBindingCode, map[string]any{"Code": codes.New}),
		i18n.Translate(lang, i18n.MsgEmailLoginCodeTestValidity, map[string]any{"Minutes": int(model.EmailBindingTTL / time.Minute)}))
	var unconfirmed *common.MailUnconfirmedError // the code tells whether it arrived
	if err := settings.Send(i18n.Translate(lang, i18n.MsgEmailLoginCodeTestSubject, names), email, content); err != nil && !errors.As(err, &unconfirmed) {
		return nil, err
	}
	payload, err := common.Marshal(mailTestPayload{Hash: codes.NewHash, Digest: digest})
	if err != nil {
		return nil, err
	}
	expiresAt := time.Now().Add(model.EmailBindingTTL)
	token, _, err := model.CreateAuthFlow(model.AuthFlowCreate{
		Purpose: model.AuthFlowPurposeMailTest, UserId: account.Id, Payload: string(payload), ExpiresAt: expiresAt,
	})
	if err != nil {
		return nil, err
	}
	return &MailTest{FlowToken: token, Email: email, ExpiresAt: expiresAt.Unix()}, nil
}

// FinishMailTest accepts the code of a test mail that was sent to the
// administrator with exactly these settings, once. Wrong codes are not counted:
// nobody but the administrator, who may change the settings anyway, can enter
// them, and the code protects from a mistake, not from an attack.
func FinishMailTest(account *model.User, settings common.MailSettings, token, code string) error {
	match := model.AuthFlowMatch{Purpose: model.AuthFlowPurposeMailTest, UserId: account.Id}
	flow, err := model.GetAuthFlow(token, match)
	if err != nil {
		return mailTestError(err)
	}
	digest, err := mailTestDigest(settings, model.NormalizeEmail(account.Email))
	if err != nil {
		return err
	}
	var payload mailTestPayload
	if common.UnmarshalJsonStr(flow.Payload, &payload) != nil || payload.Digest != digest {
		return ErrMailTestInvalid
	}
	if code, err = common.ValidateNumericCode(strings.TrimSpace(code)); err != nil || !common.ValidatePasswordAndHash(code, payload.Hash) {
		return ErrMailTestCodeInvalid
	}
	_, err = model.ConsumeAuthFlow(token, match)
	return mailTestError(err)
}

func mailTestError(err error) error {
	if errors.Is(err, model.ErrAuthFlowInvalid) || errors.Is(err, model.ErrAuthFlowExpired) || errors.Is(err, model.ErrAuthFlowConsumed) {
		return ErrMailTestInvalid
	}
	return err
}
