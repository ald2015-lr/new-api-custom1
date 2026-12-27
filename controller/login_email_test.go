package controller

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/logger"
)

// loginEmailTest is the fixture of the email step: two servers on one
// database, the switch on for 30 minutes, no captcha, no rules for addresses,
// and a mail server.
type loginEmailTest struct {
	*authGuardTest
	nodes   [2]*gin.Engine
	mailbox *securityMailbox
	// logged is what the server logged.
	logged *bytes.Buffer
}

func setupLoginEmailTest(t *testing.T) *loginEmailTest {
	t.Helper()
	env := &loginEmailTest{authGuardTest: setupAuthGuardTest(t), mailbox: newSecurityMailbox(t), logged: &bytes.Buffer{}}
	enabled, minutes, verification, register, optionMap := common.LoginEmailCodeEnabled, common.LoginEmailCodeTrustMinutes, common.EmailVerificationEnabled, common.RegisterEnabled, common.OptionMap
	qqNumber, domains, aliases, whitelist := common.EmailQQNumericOnlyEnabled, common.EmailDomainRestrictionEnabled, common.EmailAliasRestrictionEnabled, common.EmailDomainWhitelist
	t.Cleanup(func() {
		common.EmailQQNumericOnlyEnabled, common.EmailDomainRestrictionEnabled, common.EmailAliasRestrictionEnabled, common.EmailDomainWhitelist = qqNumber, domains, aliases, whitelist
		common.LoginEmailCodeEnabled, common.LoginEmailCodeTrustMinutes, common.EmailVerificationEnabled, common.RegisterEnabled = enabled, minutes, verification, register
		common.OptionMap = optionMap
	})
	require.NoError(t, env.db.AutoMigrate(&model.NoticePopupAck{}))
	env.db.Logger = logger.Default.LogMode(logger.Silent)
	common.LoginCaptchaEnabled = false
	common.LoginEmailCodeEnabled, common.LoginEmailCodeTrustMinutes = true, 30
	common.EmailQQNumericOnlyEnabled, common.EmailDomainRestrictionEnabled, common.EmailAliasRestrictionEnabled = false, false, false
	common.OptionMap = map[string]string{"EmailProvider": "smtp", "SMTPServer": common.SMTPServer}
	serializeSQLiteWriters(t)

	common.LogWriterMu.Lock()
	out, errOut := gin.DefaultWriter, gin.DefaultErrorWriter
	gin.DefaultWriter, gin.DefaultErrorWriter = env.logged, env.logged
	common.LogWriterMu.Unlock()
	t.Cleanup(func() {
		common.LogWriterMu.Lock()
		gin.DefaultWriter, gin.DefaultErrorWriter = out, errOut
		common.LogWriterMu.Unlock()
	})
	for i := range env.nodes {
		node := gin.New()
		node.POST("/api/user/login", Login)
		node.POST("/api/user/login/email/send", SendLoginEmailCode)
		node.POST("/api/user/login/email/verify", VerifyLoginEmailCode)
		node.POST("/api/user/register", Register)
		// The end of every third-party callback.
		node.GET("/api/oauth/:provider", func(c *gin.Context) {
			user, err := model.FindPasswordLoginUser(c.Query("name"))
			require.NoError(t, err)
			setupLogin(user, nil, c)
		})
		env.nodes[i] = node
	}
	return env
}

type loginEmailAnswer struct {
	Success     bool   `json:"success"`
	Code        string `json:"code"`
	Message     string `json:"message"`
	WaitSeconds int64  `json:"wait_seconds"`
	Data        struct {
		AccessToken         string                             `json:"access_token"`
		RequireVerification bool                               `json:"require_verification"`
		FlowToken           string                             `json:"flow_token"`
		Methods             []service.VerificationMethodOption `json:"methods"`
		User                struct {
			Email string `json:"email"`
		} `json:"user"`
		Email               string `json:"email"`
		EmailRequired       bool   `json:"email_required"`
		EmailChangeRequired bool   `json:"email_change_required"`
		ExpiresAt           int64  `json:"expires_at"`
		ResendAt            int64  `json:"resend_at"`
		RetryAfter          int64  `json:"retry_after"`
		AttemptsLeft        int    `json:"attempts_left"`
		Unconfirmed         bool   `json:"unconfirmed"`
	} `json:"data"`
	raw string
}

// loginBrowser keeps the cookies it gets, by path and age, and talks to one of
// the servers.
type loginBrowser struct {
	t    *testing.T
	env  *loginEmailTest
	node int
	ip   string
	jar  *cookiejar.Jar
}

func (env *loginEmailTest) browser(t *testing.T, node int, ip string) *loginBrowser {
	t.Helper()
	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	return &loginBrowser{t: t, env: env, node: node, ip: ip, jar: jar}
}

func (browser *loginBrowser) call(method, target string, body map[string]string) loginEmailAnswer {
	encoded, _ := common.Marshal(body)
	request := httptest.NewRequest(method, "https://site.example.com"+target, bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	request.RemoteAddr = browser.ip + ":4321"
	for _, cookie := range browser.jar.Cookies(request.URL) {
		request.AddCookie(cookie)
	}
	recorder := httptest.NewRecorder()
	browser.env.nodes[browser.node].ServeHTTP(recorder, request)
	browser.jar.SetCookies(request.URL, recorder.Result().Cookies())
	answer := loginEmailAnswer{raw: recorder.Body.String()}
	assert.NoError(browser.t, common.UnmarshalJsonStr(answer.raw, &answer), answer.raw)
	return answer
}

func (browser *loginBrowser) login(name string) loginEmailAnswer {
	return browser.call(http.MethodPost, "/api/user/login", map[string]string{"username": name, "password": authGuardTestPassword})
}

func (browser *loginBrowser) challenge(name string) string {
	browser.t.Helper()
	answer := browser.login(name)
	require.True(browser.t, answer.Success && answer.Data.RequireVerification, answer.raw)
	return answer.Data.FlowToken
}

func (browser *loginBrowser) send(flow, email string) loginEmailAnswer {
	return browser.call(http.MethodPost, "/api/user/login/email/send", map[string]string{"flow_token": flow, "email": email})
}

func (browser *loginBrowser) verify(flow, code string) loginEmailAnswer {
	return browser.call(http.MethodPost, "/api/user/login/email/verify", map[string]string{"flow_token": flow, "code": code})
}

// signIn signs in with a code from the mail to receiver.
func (browser *loginBrowser) signIn(name, receiver string) loginEmailAnswer {
	browser.t.Helper()
	flow := browser.challenge(name)
	sent := browser.send(flow, "")
	require.True(browser.t, sent.Success, sent.raw)
	answer := browser.verify(flow, browser.env.mailbox.code(browser.t, receiver))
	require.NotEmpty(browser.t, answer.Data.AccessToken, answer.raw)
	return answer
}

// trustCookies are the cookies of trusted browsers that a request to path
// would carry.
func (browser *loginBrowser) trustCookies(path string) []*http.Cookie {
	target, _ := url.Parse("https://site.example.com" + path)
	return slices.DeleteFunc(browser.jar.Cookies(target), func(cookie *http.Cookie) bool { return !strings.HasPrefix(cookie.Name, "new_api_login_trust_") })
}

func (browser *loginBrowser) setTrustCookie(userID int, token string) {
	target, _ := url.Parse("https://site.example.com/api/user/login")
	browser.jar.SetCookies(target, []*http.Cookie{{Name: fmt.Sprintf("new_api_login_trust_%d", userID), Value: token, Path: target.Path}})
}

func otherCode(code string) string {
	if code == "111111" {
		return "222222"
	}
	return "111111"
}

func sessionCount(t *testing.T, userID int) int64 {
	t.Helper()
	count, err := model.CountActiveUserSessions(userID, time.Now().Unix())
	require.NoError(t, err)
	return count
}

// changeCode changes the stored state of the code of every open email step, as
// time would.
func (env *loginEmailTest) changeCode(t *testing.T, change func(code map[string]any)) {
	t.Helper()
	var flows []model.AuthFlow
	require.NoError(t, env.db.Where("purpose = ? AND consumed_at IS NULL", model.AuthFlowPurposeLoginVerification).Find(&flows).Error)
	require.NotEmpty(t, flows)
	for _, flow := range flows {
		var payload map[string]any
		require.NoError(t, common.UnmarshalJsonStr(flow.Payload, &payload))
		change(payload["email_code"].(map[string]any))
		encoded, err := common.Marshal(payload)
		require.NoError(t, err)
		require.NoError(t, env.db.Model(&flow).Update("payload", string(encoded)).Error)
	}
}

func (env *loginEmailTest) endResendWait(t *testing.T) {
	env.changeCode(t, func(code map[string]any) { delete(code, "resend_at") })
}

// atOnce sends 32 requests at the same moment, half to each server, and counts
// the codes of the refusals and the successes.
func (env *loginEmailTest) atOnce(t *testing.T, request func(browser *loginBrowser) loginEmailAnswer) map[string]int {
	t.Helper()
	start, answers := make(chan struct{}), make(chan loginEmailAnswer, 32)
	var group sync.WaitGroup
	for i := range 32 {
		group.Go(func() {
			parallel := env.browser(t, i%2, authGuardTestIP)
			<-start
			answers <- request(parallel)
		})
	}
	close(start)
	group.Wait()
	close(answers)
	codes := map[string]int{}
	for answer := range answers {
		if answer.Success {
			codes["success"]++
		} else {
			codes[answer.Code]++
		}
	}
	return codes
}

// Only an account without a stronger second step gets the email step, and only
// while the switch is on. The first step sends no mail.
func TestLoginEmailCodeChallenge(t *testing.T) {
	env := setupLoginEmailTest(t)
	createAuthGuardUser(t, env.db, "with-address", "with@example.com", common.RoleCommonUser)
	createAuthGuardUser(t, env.db, "no-address", "", common.RoleCommonUser)
	twoFactor := createAuthGuardUser(t, env.db, "two-factor", "twofactor@example.com", common.RoleCommonUser)
	require.NoError(t, env.db.Create(&model.TwoFA{UserId: twoFactor.Id, Secret: "JBSWY3DPEHPK3PXP", IsEnabled: true}).Error)
	passkey := createAuthGuardUser(t, env.db, "passkey", "", common.RoleCommonUser)
	newSecurityLoginPasskey(t, passkey.Id)
	passkeys := system_setting.GetPasskeySettings()
	previous := *passkeys
	passkeys.Enabled = true
	t.Cleanup(func() { *passkeys = previous })

	for _, enabled := range []bool{false, true} {
		common.LoginEmailCodeEnabled = enabled
		for name, methods := range map[string]string{
			"with-address": `[{"method":"email","available":true,"email":"w***h@example.com"}]`,
			"no-address":   `[{"method":"email","available":true,"email_required":true}]`,
			"two-factor":   `[{"method":"2fa","available":true}]`,
			"passkey":      `[{"method":"passkey"`,
		} {
			for _, first := range []string{"password", "third party"} {
				browser := env.browser(t, 0, authGuardTestIP)
				var answer loginEmailAnswer
				if first == "password" {
					answer = browser.login(name)
				} else {
					answer = browser.call(http.MethodGet, "/api/oauth/github?name="+name, nil)
				}
				require.True(t, answer.Success, answer.raw)
				if !enabled && strings.Contains(methods, "email") {
					assert.NotEmpty(t, answer.Data.AccessToken, "%s, %s: the switch is off", name, first)
					assert.NotContains(t, answer.raw, "require_verification")
				} else {
					assert.Contains(t, answer.raw, `"methods":`+methods, "%s, %s", name, first)
					assert.Empty(t, answer.Data.AccessToken)
				}
				for _, path := range []string{"/api/user/login", "/api/oauth/github"} {
					assert.Empty(t, browser.trustCookies(path), "only a code gives a trusted browser")
				}
			}
		}
		wrong := env.browser(t, 0, authGuardTestIP).call(http.MethodPost, "/api/user/login", map[string]string{"username": "with-address", "password": "wrong"})
		assert.JSONEq(t, loginGenericJSON, wrong.raw)
	}
	assert.Zero(t, mailCount(env.mailbox, "with@example.com"))
	assert.Zero(t, mailCount(env.mailbox, "twofactor@example.com"))
	for _, row := range authGuardAudits(t, "login") {
		assert.NotContains(t, row.Params, "verification_method")
	}
}

// One right code gives one session, on any server. A code works for its flow
// until it is used, replaced or 10 minutes old, and five wrong ones end the
// flow whatever was sent in between. Nothing that is logged or audited can be
// used to sign in.
func TestLoginEmailCodeSignIn(t *testing.T) {
	env := setupLoginEmailTest(t)
	user := createAuthGuardUser(t, env.db, "mail-anna", "anna@example.com", common.RoleCommonUser)
	browser := env.browser(t, 0, authGuardTestIP)
	elsewhere := env.browser(t, 1, authGuardTestIP)

	flow := browser.challenge("mail-anna")
	secrets := []string{flow}
	expired := browser.verify(flow, "123456")
	assert.Equal(t, "LOGIN_EMAIL_CODE_INVALID", expired.Code, "nothing was sent yet")
	assert.Equal(t, 5, expired.Data.AttemptsLeft)
	sent := browser.send(flow, "attacker@example.com")
	require.True(t, sent.Success, sent.raw)
	assert.Equal(t, "a***a@example.com", sent.Data.Email)
	assert.InDelta(t, time.Now().Add(10*time.Minute).Unix(), sent.Data.ExpiresAt, 5)
	assert.InDelta(t, time.Now().Add(time.Minute).Unix(), sent.Data.ResendAt, 5)
	assert.Zero(t, mailCount(env.mailbox, "attacker@example.com"), "the account's address counts, not the request's")
	first := env.mailbox.code(t, "anna@example.com")

	wait := elsewhere.send(flow, "")
	assert.Equal(t, "LOGIN_EMAIL_WAIT", wait.Code)
	assert.InDelta(t, 60, wait.Data.RetryAfter, 5)
	assert.Equal(t, 1, mailCount(env.mailbox, "anna@example.com"))

	env.endResendWait(t)
	require.True(t, elsewhere.send(flow, "").Success)
	second := env.mailbox.code(t, "anna@example.com")
	if first != second {
		replaced := browser.verify(flow, first)
		assert.Equal(t, "LOGIN_EMAIL_CODE_INVALID", replaced.Code, "a new code replaces the old one")
		assert.Equal(t, 4, replaced.Data.AttemptsLeft)
	}
	assert.Equal(t, "LOGIN_EMAIL_CODE_INVALID", browser.verify(flow, "12345").Code)
	env.changeCode(t, func(code map[string]any) { code["expires_at"] = time.Now().Unix() })
	assert.Equal(t, "The sign-in code has expired or was replaced by a newer one. Request a new code.", browser.verify(flow, second).Message)
	env.changeCode(t, func(code map[string]any) { code["expires_at"] = time.Now().Add(time.Minute).Unix() })
	assert.Zero(t, sessionCount(t, user.Id))

	done := elsewhere.verify(flow, second)
	require.NotEmpty(t, done.Data.AccessToken, done.raw)
	assert.EqualValues(t, 1, sessionCount(t, user.Id))
	assert.Equal(t, "AUTH_FLOW_INVALID", browser.verify(flow, second).Code, "a used flow")
	assert.Equal(t, "AUTH_FLOW_INVALID", browser.send(flow, "").Code)
	login := lastAuthGuardAudit(t, "login")
	assert.Equal(t, map[string]any{"method": "password", "verification_method": "email"}, login.Params)
	assert.Equal(t, map[string]any{"method": "password", "email": "anna@example.com", "outcome": "sent"}, lastAuthGuardAudit(t, "user.login_email_code").Params)

	// Five wrong codes end the flow, also when a new one is sent in between.
	flow = browser.challenge("mail-anna")
	secrets = append(secrets, flow, elsewhere.trustCookies("/api/user/login")[0].Value)
	require.True(t, browser.send(flow, "").Success)
	code := env.mailbox.code(t, "anna@example.com")
	for left := 4; left > 0; left-- {
		wrong := env.browser(t, left%2, authGuardTestIP).verify(flow, otherCode(code))
		assert.Equal(t, "LOGIN_EMAIL_CODE_INVALID", wrong.Code)
		assert.Equal(t, left, wrong.Data.AttemptsLeft)
		if left == 2 {
			env.endResendWait(t)
			require.True(t, browser.send(flow, "").Success)
			code = env.mailbox.code(t, "anna@example.com")
		}
	}
	ended := browser.verify(flow, otherCode(code))
	assert.Equal(t, "AUTH_FLOW_INVALID", ended.Code)
	assert.Equal(t, "Too many incorrect codes. Please sign in again.", ended.Message)
	assert.Equal(t, map[string]any{"method": "password", "reason": "invalid_code", "attempts_left": float64(0), "flow_ended": true}, lastAuthGuardAudit(t, "user.login_email_failed").Params)
	assert.Equal(t, "AUTH_FLOW_INVALID", browser.verify(flow, code).Code, "the right code after five wrong ones")
	env.endResendWait(t)
	assert.Equal(t, "AUTH_FLOW_INVALID", browser.send(flow, "").Code)

	// The step ends with its flow, with a new password and with a stronger
	// second step.
	for name, change := range map[string]func(){
		"expired": func() {
			require.NoError(t, env.db.Model(&model.AuthFlow{}).Where("1 = 1").Update("expires_at", time.Now().Add(-time.Second)).Error)
		},
		"password": func() { _, err := model.BumpUserAuthVersion(user.Id); require.NoError(t, err) },
		"factor": func() {
			require.NoError(t, env.db.Create(&model.TwoFA{UserId: user.Id, Secret: "JBSWY3DPEHPK3PXP", IsEnabled: true}).Error)
		},
		"disabled": func() {
			require.NoError(t, env.db.Model(&model.User{}).Where("id = ?", user.Id).Update("status", common.UserStatusDisabled).Error)
		},
	} {
		require.NoError(t, env.db.Model(&model.User{}).Where("id = ?", user.Id).Update("status", common.UserStatusEnabled).Error)
		require.NoError(t, env.db.Where("user_id = ?", user.Id).Delete(&model.TwoFA{}).Error)
		flow = env.browser(t, 0, authGuardTestIP).challenge("mail-anna")
		secrets = append(secrets, flow)
		require.True(t, browser.send(flow, "").Success)
		change()
		assert.Equal(t, "AUTH_FLOW_INVALID", browser.verify(flow, env.mailbox.code(t, "anna@example.com")).Code, name)
		assert.Equal(t, "AUTH_FLOW_INVALID", browser.send(flow, "").Code, name)
	}
	assert.EqualValues(t, 1, sessionCount(t, user.Id))

	for _, message := range env.mailbox.mail["anna@example.com"] {
		assert.Contains(t, message, "mail-anna")
		assert.Contains(t, message, "change your password")
		_, code, _ := strings.Cut(message, "<strong>")
		secrets = append(secrets, code[:6])
	}
	// What the database, the audit log and the server log keep.
	var flows []model.AuthFlow
	require.NoError(t, env.db.Find(&flows).Error)
	var rows []model.AuditLog
	require.NoError(t, model.LOG_DB.Find(&rows).Error)
	require.NotEmpty(t, rows)
	common.LogWriterMu.Lock()
	kept := env.logged.String()
	common.LogWriterMu.Unlock()
	for _, stored := range flows {
		kept += stored.TokenHash + stored.Payload
	}
	for _, row := range rows {
		other, err := common.Marshal(row.Other)
		require.NoError(t, err)
		kept += row.Content + string(other)
	}
	for _, secret := range secrets {
		assert.NotContains(t, kept, secret)
	}
}

// Parallel requests to two servers never get more than five guesses out of a
// flow, more than one session out of a code, or more than one mail at once.
func TestLoginEmailCodeHoldsUnderParallelRequests(t *testing.T) {
	env := setupLoginEmailTest(t)
	user := createAuthGuardUser(t, env.db, "mail-ben", "ben@example.com", common.RoleCommonUser)
	browser := env.browser(t, 0, authGuardTestIP)
	flow := browser.challenge("mail-ben")
	sends := env.atOnce(t, func(browser *loginBrowser) loginEmailAnswer { return browser.send(flow, "") })
	assert.Equal(t, 1, sends["success"], sends)
	assert.Equal(t, 1, mailCount(env.mailbox, "ben@example.com"))
	code := env.mailbox.code(t, "ben@example.com")
	guesses := env.atOnce(t, func(browser *loginBrowser) loginEmailAnswer { return browser.verify(flow, otherCode(code)) })
	assert.Equal(t, map[string]int{"LOGIN_EMAIL_CODE_INVALID": 4, "AUTH_FLOW_INVALID": 28}, guesses)
	assert.Len(t, authGuardAudits(t, "user.login_email_failed"), 5, "guesses that were compared")
	assert.Equal(t, "AUTH_FLOW_INVALID", browser.verify(flow, code).Code)
	assert.Zero(t, sessionCount(t, user.Id))

	flow = browser.challenge("mail-ben")
	require.True(t, browser.send(flow, "").Success)
	code = env.mailbox.code(t, "ben@example.com")
	wins := env.atOnce(t, func(browser *loginBrowser) loginEmailAnswer { return browser.verify(flow, code) })
	assert.Equal(t, 1, wins["success"], wins)
	assert.EqualValues(t, 1, sessionCount(t, user.Id))
}

// An account without an address gets one at sign-in: checked like any other,
// written together with the session and never before the right code.
func TestLoginEmailCodeAddsTheMissingAddress(t *testing.T) {
	env := setupLoginEmailTest(t)
	other := createAuthGuardUser(t, env.db, "mail-other", "other@example.com", common.RoleCommonUser)
	user := createAuthGuardUser(t, env.db, "mail-cara", "", common.RoleCommonUser)
	address := func(id int) string {
		account, err := model.GetUserById(id, false)
		require.NoError(t, err)
		return account.Email
	}
	step := 0
	browserFor := func() *loginBrowser {
		step++
		return env.browser(t, step%2, fmt.Sprintf("198.51.100.%d", step))
	}

	browser := browserFor()
	flow := browser.challenge("mail-cara")
	assert.Equal(t, "LOGIN_EMAIL_REQUIRED", browser.send(flow, " ").Code)
	assert.Equal(t, "EMAIL_ADDRESS_REJECTED", browser.send(flow, "not an address").Code)
	assert.Equal(t, "EMAIL_ALREADY_TAKEN", browser.send(flow, "Other@Example.com").Code)
	sent := browserFor().send(flow, "Typo@Example.com")
	require.True(t, sent.Success, sent.raw)
	assert.Equal(t, 1, mailCount(env.mailbox, "typo@example.com"))
	assert.Equal(t, "LOGIN_EMAIL_WAIT", browserFor().send(flow, "cara@example.com").Code)
	env.endResendWait(t)
	require.True(t, browserFor().send(flow, "cara@example.com").Success, "a corrected address")
	assert.Empty(t, address(user.Id))
	assert.Zero(t, sessionCount(t, user.Id))
	typo, right := env.mailbox.code(t, "typo@example.com"), env.mailbox.code(t, "cara@example.com")
	if typo != right {
		assert.Equal(t, "LOGIN_EMAIL_CODE_INVALID", browser.verify(flow, typo).Code)
	}

	// Somebody else takes the address before the code is entered.
	require.NoError(t, env.db.Model(other).Update("email", "cara@example.com").Error)
	assert.Equal(t, "EMAIL_ALREADY_TAKEN", browser.verify(flow, right).Code)
	assert.Empty(t, address(user.Id))
	assert.Zero(t, sessionCount(t, user.Id))
	require.NoError(t, env.db.Model(other).Update("email", "other@example.com").Error)
	assert.Equal(t, "LOGIN_EMAIL_CODE_INVALID", browser.verify(flow, right).Code, "the code is void")
	require.True(t, browserFor().send(flow, "cara@example.com").Success, "without another wait")
	done := browser.verify(flow, env.mailbox.code(t, "cara@example.com"))
	require.NotEmpty(t, done.Data.AccessToken, done.raw)
	assert.Equal(t, "cara@example.com", done.Data.User.Email)
	assert.Equal(t, "cara@example.com", address(user.Id))
	assert.EqualValues(t, 1, sessionCount(t, user.Id))
	bound := lastAuthGuardAudit(t, "user.login_email_bound")
	assert.Equal(t, map[string]any{"method": "password", "email": "cara@example.com"}, bound.Params)
	assert.Equal(t, user.Id, bound.UserId)
	require.Eventually(t, func() bool {
		env.mailbox.mutex.Lock()
		defer env.mailbox.mutex.Unlock()
		messages := env.mailbox.mail["cara@example.com"]
		return strings.Contains(messages[len(messages)-1], "security")
	}, 10*time.Second, 10*time.Millisecond, "the security notice")
	assert.NotContains(t, env.mailbox.mail["typo@example.com"][0], "mail-cara", "a stranger may read it")

	// The account gets an address in another tab, before and after a code was
	// sent: the step goes on with that address.
	user = createAuthGuardUser(t, env.db, "mail-dora", "", common.RoleCommonUser)
	flow = browser.challenge("mail-dora")
	require.True(t, browserFor().send(flow, "dora-old@example.com").Success)
	require.NoError(t, env.db.Model(user).Update("email", "dora@example.com").Error)
	changed := browser.verify(flow, env.mailbox.code(t, "dora-old@example.com"))
	assert.Equal(t, "LOGIN_EMAIL_CHANGED", changed.Code)
	assert.Equal(t, "d***a@example.com", changed.Data.Email)
	assert.Equal(t, "dora@example.com", address(user.Id))
	assert.Zero(t, sessionCount(t, user.Id))
	require.True(t, browser.send(flow, "dora-old@example.com").Success)
	assert.Equal(t, 1, mailCount(env.mailbox, "dora@example.com"))
	require.NotEmpty(t, browser.verify(flow, env.mailbox.code(t, "dora@example.com")).Data.AccessToken)
	assert.Equal(t, "dora@example.com", address(user.Id))

	// Two accounts, one address, at the same moment: one gets it.
	flows, codes := make([]string, 2), make([]string, 2)
	accounts := make([]*model.User, 2)
	for i := range flows {
		accounts[i] = createAuthGuardUser(t, env.db, fmt.Sprintf("mail-twin%d", i), "", common.RoleCommonUser)
		flows[i] = browser.challenge(accounts[i].Username)
		require.True(t, browserFor().send(flows[i], "twin@example.com").Success)
		codes[i] = env.mailbox.code(t, "twin@example.com")
	}
	answers := make([]loginEmailAnswer, 2)
	var group sync.WaitGroup
	for i := range flows {
		group.Go(func() { answers[i] = env.browser(t, i, authGuardTestIP).verify(flows[i], codes[i]) })
	}
	group.Wait()
	assert.NotEqual(t, answers[0].Success, answers[1].Success, "%s\n%s", answers[0].raw, answers[1].raw)
	assert.ElementsMatch(t, []string{"", "EMAIL_ALREADY_TAKEN"}, []string{answers[0].Code, answers[1].Code})
	assert.ElementsMatch(t, []string{"", "twin@example.com"}, []string{address(accounts[0].Id), address(accounts[1].Id)})
	assert.EqualValues(t, 1, sessionCount(t, accounts[0].Id)+sessionCount(t, accounts[1].Id))

	// Five different addresses a day, taken ones included.
	createAuthGuardUser(t, env.db, "mail-eve", "", common.RoleCommonUser)
	flow = browser.challenge("mail-eve")
	assert.Equal(t, "EMAIL_ALREADY_TAKEN", browserFor().send(flow, "other@example.com").Code)
	for i := range 4 {
		require.True(t, browserFor().send(flow, fmt.Sprintf("eve%d@example.com", i)).Success)
		env.endResendWait(t)
	}
	limited := browserFor().send(flow, "eve-more@example.com")
	assert.Equal(t, "LOGIN_EMAIL_LIMIT", limited.Code)
	assert.EqualValues(t, 24*60*60, limited.Data.RetryAfter)
	assert.True(t, browserFor().send(flow, "eve3@example.com").Success, "an address that was tried before")
}

// proveAddress enters the right code to the refused address of an account and
// returns the flow, which needs another address now.
func (browser *loginBrowser) proveAddress(name, email string) (flow string, answer loginEmailAnswer) {
	browser.t.Helper()
	flow = browser.challenge(name)
	sent := browser.send(flow, "")
	require.True(browser.t, sent.Success, sent.raw)
	answer = browser.verify(flow, browser.env.mailbox.code(browser.t, email))
	require.True(browser.t, answer.Success, answer.raw)
	browser.env.endResendWait(browser.t)
	return flow, answer
}

// An account whose address the rules of the site refuse by now replaces it at
// sign-in: first a code to that address, then one to the new address. Until the
// second code nothing is given out or written.
func TestLoginEmailCodeReplacesARefusedAddress(t *testing.T) {
	env := setupLoginEmailTest(t)
	user := createAuthGuardUser(t, env.db, "mail-jana", "Letters@qq.com", common.RoleCommonUser)
	createAuthGuardUser(t, env.db, "mail-owner", "55555555@qq.com", common.RoleCommonUser)
	address := func(id int) string {
		account, err := model.GetUserById(id, false)
		require.NoError(t, err)
		return account.Email
	}
	step := 0
	browserFor := func() *loginBrowser {
		step++
		return env.browser(t, step%2, fmt.Sprintf("198.51.100.%d", step))
	}

	// No rule, or one that no address could meet: nothing is asked.
	browser := env.browser(t, 0, authGuardTestIP)
	assert.Contains(t, browser.login("mail-jana").raw, `"methods":[{"method":"email","available":true,"email":"l***s@qq.com"}]`)
	browser.signIn("mail-jana", "letters@qq.com")
	assert.NotEmpty(t, browser.login("mail-jana").Data.AccessToken, "a trusted browser")
	common.EmailDomainRestrictionEnabled, common.EmailDomainWhitelist = true, nil
	assert.NotContains(t, browserFor().login("mail-jana").raw, "email_change_required")
	common.EmailDomainRestrictionEnabled = false

	// Part one: the code goes to the address of the account only.
	common.EmailQQNumericOnlyEnabled = true
	challenge := browser.login("mail-jana")
	assert.Contains(t, challenge.raw, `"methods":[{"method":"email","available":true,"email":"l***s@qq.com","email_change_required":true,"email_change_reason":"qq_number"}]`,
		"also in a trusted browser")
	flow := challenge.Data.FlowToken
	sent := browser.send(flow, "123456789@qq.com")
	require.True(t, sent.Success, sent.raw)
	assert.Equal(t, "l***s@qq.com", sent.Data.Email)
	assert.Zero(t, mailCount(env.mailbox, "123456789@qq.com"), "nothing replaces an address that is not proved")
	old := env.mailbox.code(t, "letters@qq.com")
	for left := 4; left > 0; left-- {
		assert.Equal(t, left, browser.verify(flow, otherCode(old)).Data.AttemptsLeft)
	}
	sessions := sessionCount(t, user.Id)
	fresh := browserFor()
	proved := fresh.verify(flow, old)
	assert.True(t, proved.Success && proved.Data.RequireVerification, proved.raw)
	assert.Equal(t, flow, proved.Data.FlowToken)
	assert.Equal(t, challenge.Data.ExpiresAt, proved.Data.ExpiresAt)
	assert.Contains(t, proved.raw, `"methods":[{"method":"email","available":true,"email_required":true,"email_change_required":true,"email_change_reason":"qq_number","email_rules":{"qq_number":true}}]`)
	assert.NotContains(t, proved.raw, "mail-jana")
	assert.Empty(t, proved.Data.AccessToken)
	assert.Empty(t, fresh.trustCookies("/api/user/login"))
	assert.Equal(t, sessions, sessionCount(t, user.Id))
	assert.Equal(t, "Letters@qq.com", address(user.Id))
	for name, again := range map[string]loginEmailAnswer{"the same code": browserFor().verify(flow, old), "no address": browserFor().send(flow, "")} {
		assert.Equal(t, "LOGIN_EMAIL_REQUIRED", again.Code, name)
		assert.True(t, again.Data.EmailRequired && again.Data.EmailChangeRequired, "%s: %s", name, again.raw)
	}

	// Part two: an address the site accepts and nobody else has. Its first mail
	// need not wait for the one of part one, and its attempts are its own.
	for _, refused := range []string{"letters@qq.com", "other-letters@qq.com"} {
		answer := browserFor().send(flow, refused)
		assert.Equal(t, "EMAIL_ADDRESS_REJECTED", answer.Code, refused)
		assert.Contains(t, answer.Message, "123456789@qq.com")
	}
	taken := browserFor().send(flow, "55555555@qq.com")
	assert.Equal(t, "EMAIL_ALREADY_TAKEN", taken.Code)
	assert.Contains(t, taken.Message, "Sign in with that account, use another address, or contact the administrator.")
	sent = browserFor().send(flow, " 123456789@QQ.com ")
	require.True(t, sent.Success, sent.raw)
	assert.Equal(t, "123456789@qq.com", sent.Data.Email, "a typing error must be visible")
	code := env.mailbox.code(t, "123456789@qq.com")
	for left := 4; left > 0; left-- {
		assert.Equal(t, left, browserFor().verify(flow, otherCode(code)).Data.AttemptsLeft)
	}
	assert.Equal(t, "Letters@qq.com", address(user.Id))
	assert.Equal(t, sessions, sessionCount(t, user.Id))
	done := fresh.verify(flow, code)
	require.NotEmpty(t, done.Data.AccessToken, done.raw)
	assert.Equal(t, "123456789@qq.com", done.Data.User.Email)
	assert.Equal(t, "123456789@qq.com", address(user.Id))
	assert.Equal(t, sessions+1, sessionCount(t, user.Id))
	assert.NotEmpty(t, fresh.login("mail-jana").Data.AccessToken, "trusted from the second code on")
	assert.Equal(t, map[string]any{"method": "password", "from": "l***s@qq.com", "to": "12***89@qq.com"}, lastAuthGuardAudit(t, "user.login_email_changed").Params)
	require.Eventually(t, func() bool {
		env.mailbox.mutex.Lock()
		defer env.mailbox.mutex.Unlock()
		last := func(receiver string) string { return env.mailbox.mail[receiver][len(env.mailbox.mail[receiver])-1] }
		return strings.Contains(last("letters@qq.com"), "Email address changed") && strings.Contains(last("123456789@qq.com"), "Email address confirmed")
	}, 10*time.Second, 10*time.Millisecond, "the notices to both addresses")
	assert.NotContains(t, env.mailbox.mail["123456789@qq.com"][0], "mail-jana", "a stranger may read it")

	// The other rules, and an account without an address.
	common.EmailQQNumericOnlyEnabled = false
	common.EmailDomainRestrictionEnabled, common.EmailDomainWhitelist = true, []string{"example.com", "qq.com"}
	common.EmailAliasRestrictionEnabled = true
	rules := `"email_rules":{"domains":["example.com","qq.com"],"no_alias":true}`
	createAuthGuardUser(t, env.db, "mail-domain", "domain@example.org", common.RoleCommonUser)
	createAuthGuardUser(t, env.db, "mail-alias", "first.last@example.com", common.RoleCommonUser)
	createAuthGuardUser(t, env.db, "mail-none", "", common.RoleCommonUser)
	for name, email := range map[string]string{"mail-domain": "domain@example.org", "mail-alias": "first.last@example.com"} {
		browser := browserFor()
		assert.Contains(t, browser.login(name).raw, `"email_change_required":true,"email_change_reason":"not_allowed"}]`, name)
		flow, proved := browser.proveAddress(name, email)
		assert.Contains(t, proved.raw, rules, name)
		assert.Equal(t, "EMAIL_ADDRESS_REJECTED", browserFor().send(flow, email).Code, name)
		require.True(t, browserFor().send(flow, name+"@example.com").Success)
		require.NotEmpty(t, browser.verify(flow, env.mailbox.code(t, name+"@example.com")).Data.AccessToken)
	}
	assert.Contains(t, browser.login("mail-none").raw, `"methods":[{"method":"email","available":true,"email_required":true,`+rules+`}]`)

	// A stronger second step stands on its own.
	require.NoError(t, env.db.Create(&model.TwoFA{UserId: createAuthGuardUser(t, env.db, "mail-factor", "factor@example.org", common.RoleCommonUser).Id, Secret: "JBSWY3DPEHPK3PXP", IsEnabled: true}).Error)
	assert.Contains(t, browser.login("mail-factor").raw, `"methods":[{"method":"2fa","available":true}]`)
}

// Whatever happens to the address of the account between the two codes, the
// proof of the old one is not worth more than that address, and the limits hold
// for both parts together.
func TestLoginEmailCodeReplacementCannotBeBypassed(t *testing.T) {
	env := setupLoginEmailTest(t)
	common.EmailQQNumericOnlyEnabled = true
	user := createAuthGuardUser(t, env.db, "mail-kira", "kira@qq.com", common.RoleCommonUser)
	set := func(values map[string]any) {
		require.NoError(t, env.db.Model(&model.User{}).Where("id = ?", user.Id).Updates(values).Error)
	}
	step := 0
	browserFor := func() *loginBrowser {
		step++
		return env.browser(t, step%2, fmt.Sprintf("198.51.100.%d", step))
	}
	browser := env.browser(t, 0, authGuardTestIP)

	// An administrator changes or removes the address, or the password changes:
	// before the first code, between the codes, and before the second code.
	for name, change := range map[string]map[string]any{
		"changed":  {"email": "987654321@qq.com"},
		"removed":  {"email": ""},
		"password": {"auth_version": 2},
	} {
		for _, moment := range []string{"first code", "between", "second code"} {
			middleware.ClearLoginEmailLimit(context.Background(), user.Id)
			set(map[string]any{"email": "kira@qq.com", "auth_version": 1})
			var flow, receiver string
			if moment == "first code" {
				flow, receiver = browser.challenge("mail-kira"), "kira@qq.com"
				require.True(t, browser.send(flow, "").Success)
			} else {
				flow, _ = browser.proveAddress("mail-kira", "kira@qq.com")
			}
			if moment == "second code" {
				receiver = "123456789@qq.com"
				require.True(t, browserFor().send(flow, receiver).Success)
			}
			env.endResendWait(t)
			set(change)
			answers := []loginEmailAnswer{browserFor().send(flow, "123456789@qq.com")}
			if receiver != "" {
				answers = append(answers, browserFor().verify(flow, env.mailbox.code(t, receiver)))
			}
			for _, answer := range answers {
				assert.Equal(t, "AUTH_FLOW_INVALID", answer.Code, "%s, %s: %s", name, moment, answer.raw)
				if name != "password" {
					assert.Equal(t, "The email address of this account has changed. Please sign in again.", answer.Message)
				}
			}
		}
	}
	account, err := model.GetUserById(user.Id, false)
	require.NoError(t, err)
	assert.NotEqual(t, "123456789@qq.com", account.Email)
	assert.Zero(t, sessionCount(t, user.Id))

	// The same in the middle of a request, after its first look at the account,
	// and a newer code sent at that moment.
	set(map[string]any{"email": "kira@qq.com", "auth_version": 1})
	middleware.ClearLoginEmailLimit(context.Background(), user.Id)
	flow := browser.challenge("mail-kira")
	require.True(t, browser.send(flow, "").Success)
	login, err := service.RequireLoginEmailVerification(flow)
	require.NoError(t, err)
	_, err = login.CheckCode(env.mailbox.code(t, "kira@qq.com"))
	require.NoError(t, err)
	env.endResendWait(t)
	require.True(t, browser.send(flow, "").Success)
	_, err = login.Complete("", "")
	assert.ErrorIs(t, err, service.ErrLoginEmailCodeExpired)
	flow, _ = browser.proveAddress("mail-kira", "kira@qq.com")
	require.True(t, browserFor().send(flow, "123456789@qq.com").Success)
	login, err = service.RequireLoginEmailVerification(flow)
	require.NoError(t, err)
	_, err = login.CheckCode(env.mailbox.code(t, "123456789@qq.com"))
	require.NoError(t, err)
	set(map[string]any{"email": "987654321@qq.com"})
	_, err = login.Complete("", "")
	assert.ErrorIs(t, err, service.ErrLoginEmailEnded)
	set(map[string]any{"email": ""})
	flow = browser.challenge("mail-kira")
	login, err = service.RequireLoginEmailVerification(flow)
	require.NoError(t, err)
	set(map[string]any{"email": "987654321@qq.com"})
	require.True(t, browserFor().send(flow, "").Success, "a code to the address the account got meanwhile")
	env.endResendWait(t)
	_, err = login.SendCode("123456789@qq.com", true, "en")
	assert.ErrorIs(t, err, model.ErrLoginEmailChanged, "a typed address does not get around the one of the account")
	assert.False(t, browserFor().verify(flow, env.mailbox.code(t, "123456789@qq.com")).Success)
	account, err = model.GetUserById(user.Id, false)
	require.NoError(t, err)
	assert.Equal(t, "987654321@qq.com", account.Email)
	assert.Zero(t, sessionCount(t, user.Id))

	// Two sign-ins that both proved the address: one replaces it.
	set(map[string]any{"email": "kira@qq.com", "auth_version": 1})
	middleware.ClearLoginEmailLimit(context.Background(), user.Id)
	flows, codes, answers := make([]string, 2), make([]string, 2), make([]loginEmailAnswer, 2)
	targets := []string{"111111111@qq.com", "222222222@qq.com"}
	for i := range flows {
		flows[i], _ = browser.proveAddress("mail-kira", "kira@qq.com")
		require.True(t, browserFor().send(flows[i], targets[i]).Success)
		codes[i] = env.mailbox.code(t, targets[i])
	}
	var group sync.WaitGroup
	for i := range flows {
		group.Go(func() { answers[i] = env.browser(t, i, authGuardTestIP).verify(flows[i], codes[i]) })
	}
	group.Wait()
	assert.ElementsMatch(t, []string{"", "AUTH_FLOW_INVALID"}, []string{answers[0].Code, answers[1].Code}, "%s\n%s", answers[0].raw, answers[1].raw)
	assert.EqualValues(t, 1, sessionCount(t, user.Id))

	// Parallel requests: the first code opens the second part once, and five
	// guesses are all there are in it.
	set(map[string]any{"email": "kira@qq.com"})
	middleware.ClearLoginEmailLimit(context.Background(), user.Id)
	flow = browser.challenge("mail-kira")
	require.True(t, browser.send(flow, "").Success)
	code := env.mailbox.code(t, "kira@qq.com")
	opened := env.atOnce(t, func(browser *loginBrowser) loginEmailAnswer { return browser.verify(flow, code) })
	assert.Equal(t, 1, opened["success"], opened)
	env.endResendWait(t)
	require.True(t, browserFor().send(flow, "333333333@qq.com").Success)
	code = env.mailbox.code(t, "333333333@qq.com")
	guesses := env.atOnce(t, func(browser *loginBrowser) loginEmailAnswer { return browser.verify(flow, otherCode(code)) })
	assert.Equal(t, map[string]int{"LOGIN_EMAIL_CODE_INVALID": 4, "AUTH_FLOW_INVALID": 28}, guesses)
	assert.Equal(t, "AUTH_FLOW_INVALID", browser.verify(flow, code).Code)
	assert.EqualValues(t, 1, sessionCount(t, user.Id))

	// Ten mails an hour, to both addresses together.
	middleware.ClearLoginEmailLimit(context.Background(), user.Id)
	flow, _ = browser.proveAddress("mail-kira", "kira@qq.com")
	for range 9 {
		require.True(t, browserFor().send(flow, "444444444@qq.com").Success)
		env.endResendWait(t)
	}
	assert.Equal(t, "LOGIN_EMAIL_LIMIT", browserFor().send(flow, "444444444@qq.com").Code)
}

// Ten mails an hour and thirty a day for an account; a mail that could not be
// sent is not one of them. Without mail nobody gets in, and the code can be
// requested again at once.
func TestLoginEmailCodeLimitsAndFailedMail(t *testing.T) {
	for _, store := range []string{"memory", "redis"} {
		t.Run(store, func(t *testing.T) {
			env := setupLoginEmailTest(t)
			if store == "redis" {
				server := miniredis.RunT(t)
				client := redis.NewClient(&redis.Options{Addr: server.Addr()})
				previous := common.RDB
				common.RedisEnabled, common.RDB = true, client
				t.Cleanup(func() { _ = client.Close(); common.RDB = previous })
			}
			user := createAuthGuardUser(t, env.db, "mail-finn", "finn@example.com", common.RoleCommonUser)
			browser := env.browser(t, 0, authGuardTestIP)
			flow := browser.challenge("mail-finn")

			port := common.SMTPPort
			common.SMTPPort = 1
			for range 12 {
				failed := browser.send(flow, "")
				require.Equal(t, "LOGIN_EMAIL_SEND_FAILED", failed.Code, failed.raw)
			}
			assert.Equal(t, "send_failed", lastAuthGuardAudit(t, "user.login_email_code").Params["outcome"])
			guess := browser.verify(flow, "123456")
			assert.Contains(t, guess.Message, "Request a new code.", "a code that was not sent cannot be guessed")
			assert.Equal(t, 5, guess.Data.AttemptsLeft)
			common.SMTPPort = port
			delivered := browser.challenge("mail-finn")
			require.True(t, browser.send(delivered, "").Success)
			env.endResendWait(t)
			common.SMTPPort = 1
			require.Equal(t, "LOGIN_EMAIL_SEND_FAILED", browser.send(delivered, "").Code)
			common.SMTPPort = port
			assert.Zero(t, sessionCount(t, user.Id))
			assert.NotEmpty(t, browser.verify(delivered, env.mailbox.code(t, "finn@example.com")).Data.AccessToken, "the code that was sent still works")
			env.advance(24 * time.Hour)

			for hour := range 3 {
				for i := range 10 {
					require.True(t, browser.send(flow, "").Success, "hour %d, mail %d", hour, i)
					env.endResendWait(t)
				}
				limited := browser.send(flow, "")
				assert.Equal(t, "LOGIN_EMAIL_LIMIT", limited.Code)
				if hour < 2 {
					assert.EqualValues(t, 60*60, limited.Data.RetryAfter)
				} else {
					assert.EqualValues(t, 22*60*60, limited.Data.RetryAfter, "thirty in a day")
				}
				assert.Equal(t, "limit_reached", lastAuthGuardAudit(t, "user.login_email_code").Params["outcome"])
				env.advance(time.Hour)
			}
			assert.Equal(t, "LOGIN_EMAIL_LIMIT", browser.send(flow, "").Code)
			assert.Equal(t, 1+30, mailCount(env.mailbox, "finn@example.com"))
			middleware.ClearLoginEmailLimit(context.Background(), user.Id)
			assert.True(t, browser.send(flow, "").Success, "after an administrator cleared the limit")
		})
	}
}

// onMail runs change while a mail is on its way, before the mail server confirms
// it, which it does not when change returns false.
func (env *loginEmailTest) onMail(change func(receiver string) (confirm bool)) {
	env.mailbox.mutex.Lock()
	defer env.mailbox.mutex.Unlock()
	env.mailbox.onMail = change
}

// Every mail that left counts and has its audit row, whatever became of the
// step or of the answer of the mail server meanwhile.
func TestLoginEmailCodeCountsEveryMailThatLeft(t *testing.T) {
	env := setupLoginEmailTest(t)
	createAuthGuardUser(t, env.db, "mail-lena", "lena@example.com", common.RoleCommonUser)
	browser := env.browser(t, 0, authGuardTestIP)

	// The server took the mail, but its answer got lost: the code works if the
	// mail arrives, and the next one waits and counts as always.
	env.onMail(func(string) bool { return false })
	flow := browser.challenge("mail-lena")
	sent := browser.send(flow, "")
	require.True(t, sent.Success && sent.Data.Unconfirmed, sent.raw)
	assert.InDelta(t, time.Now().Add(time.Minute).Unix(), sent.Data.ResendAt, 5)
	assert.Equal(t, map[string]any{"method": "password", "email": "lena@example.com", "outcome": "unconfirmed"}, lastAuthGuardAudit(t, "user.login_email_code").Params)
	assert.Equal(t, "LOGIN_EMAIL_WAIT", browser.send(flow, "").Code)
	assert.NotEmpty(t, browser.verify(flow, env.mailbox.code(t, "lena@example.com")).Data.AccessToken)

	// A step that is about to end gets no mail any more.
	env.onMail(nil)
	stranger := env.browser(t, 0, authGuardTestIP)
	flow = stranger.challenge("mail-lena")
	require.NoError(t, env.db.Model(&model.AuthFlow{}).Where("purpose = ? AND consumed_at IS NULL", model.AuthFlowPurposeLoginVerification).Update("expires_at", time.Now().Add(50*time.Second)).Error)
	assert.Equal(t, "AUTH_FLOW_INVALID", stranger.send(flow, "").Code)
	assert.Equal(t, 1, mailCount(env.mailbox, "lena@example.com"))

	// Somebody with the password ends each step while its mail is on its way.
	env.onMail(func(string) bool {
		env.changeCode(t, func(code map[string]any) { code["attempts"] = 5 })
		return true
	})
	for range 9 {
		assert.Equal(t, "AUTH_FLOW_INVALID", stranger.send(stranger.challenge("mail-lena"), "").Code)
	}
	assert.Equal(t, map[string]any{"method": "password", "email": "lena@example.com", "outcome": "sent", "code_unusable": true}, lastAuthGuardAudit(t, "user.login_email_code").Params)
	assert.Len(t, authGuardAudits(t, "user.login_email_code"), 10)
	assert.Equal(t, "LOGIN_EMAIL_LIMIT", stranger.send(stranger.challenge("mail-lena"), "").Code)
	assert.Equal(t, 10, mailCount(env.mailbox, "lena@example.com"))
}

// A locked account cannot finish a sign-in that a password started. Wrong mail
// codes do not lock it.
func TestLoginEmailCodeAndTheLoginLock(t *testing.T) {
	env := setupLoginEmailTest(t)
	common.LoginLockoutMaxFailures = 3
	createAuthGuardUser(t, env.db, "mail-gina", "gina@example.com", common.RoleCommonUser)
	browser := env.browser(t, 0, authGuardTestIP)
	flow := browser.challenge("mail-gina")
	require.True(t, browser.send(flow, "").Success)
	code := env.mailbox.code(t, "gina@example.com")
	for range 4 {
		assert.Equal(t, "LOGIN_EMAIL_CODE_INVALID", browser.verify(flow, otherCode(code)).Code)
	}
	for range 2 {
		assert.JSONEq(t, loginGenericJSON, env.login("mail-gina", "wrong", "").Body.String())
	}
	assert.Equal(t, "LOGIN_LOCKED", gjsonCode(t, env.login("mail-gina", "wrong", "")))
	assert.JSONEq(t, loginLockedJSON(900), browser.verify(flow, code).raw)
	assert.Equal(t, map[string]any{"method": "password", "reason": "locked", "wait_seconds": float64(900)}, lastAuthGuardAudit(t, "user.login_email_failed").Params)
	env.advance(15 * time.Minute)
	assert.NotEmpty(t, browser.verify(flow, code).Data.AccessToken, "the refusal cost no attempt")
}

// A browser that entered a code needs none for the same account for the set
// minutes, counted from the code. Nobody else profits from it.
func TestLoginEmailCodeTrustsTheBrowser(t *testing.T) {
	env := setupLoginEmailTest(t)
	user := createAuthGuardUser(t, env.db, "mail-hana", "hana@example.com", common.RoleCommonUser)
	neighbour := createAuthGuardUser(t, env.db, "mail-ian", "ian@example.com", common.RoleCommonUser)
	browser := env.browser(t, 0, authGuardTestIP)
	browser.signIn("mail-hana", "hana@example.com")

	for node, path := range []string{"/api/user/login", "/api/oauth/github"} {
		cookies := browser.trustCookies(path)
		require.Len(t, cookies, 1, path)
		assert.NotContains(t, cookies[0].Name+cookies[0].Value, "hana")
		browser.node = node
		answer := browser.login("mail-hana")
		if path != "/api/user/login" {
			answer = browser.call(http.MethodGet, path+"?name=mail-hana", nil)
		}
		require.NotEmpty(t, answer.Data.AccessToken, "%s: %s", path, answer.raw)
		assert.Equal(t, "trusted_browser", lastAuthGuardAudit(t, "login").Params["verification_method"])
	}
	assert.Empty(t, browser.trustCookies("/api/user/self"), "other requests do not carry it")
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	require.NoError(t, service.TrustLoginBrowser(c, user.Id, 1, "hana@example.com"))
	for _, cookie := range recorder.Result().Cookies() {
		assert.True(t, cookie.HttpOnly)
		assert.Equal(t, http.SameSiteStrictMode, cookie.SameSite)
		assert.Equal(t, common.SessionCookieSecure, cookie.Secure)
		assert.Equal(t, 30*60, cookie.MaxAge)
	}

	asked := func(browser *loginBrowser, name string) bool {
		t.Helper()
		answer := browser.login(name)
		require.True(t, answer.Success, answer.raw)
		return answer.Data.RequireVerification
	}
	assert.True(t, asked(env.browser(t, 0, authGuardTestIP), "mail-hana"), "another browser at the same address")
	assert.True(t, asked(browser, "mail-ian"), "another account in the same browser")

	// The token of one account under the name of another, and made-up ones.
	token := browser.trustCookies("/api/user/login")[0].Value
	for name, value := range map[string]string{"another account's": token, "forged": strings.Repeat("A", 43), "empty": ""} {
		forged := env.browser(t, 0, authGuardTestIP)
		forged.setTrustCookie(neighbour.Id, value)
		assert.True(t, asked(forged, "mail-ian"), name)
	}
	flowToken := browser.challenge("mail-ian")
	forged := env.browser(t, 0, authGuardTestIP)
	forged.setTrustCookie(neighbour.Id, flowToken)
	assert.True(t, asked(forged, "mail-ian"), "the token of a sign-in that is not finished")
	browser.signIn("mail-ian", "ian@example.com")
	assert.False(t, asked(browser, "mail-ian"))
	assert.False(t, asked(browser, "mail-hana"), "both accounts at once")

	// Time: the minutes now set, from the code on, whatever happened since.
	age := func(d time.Duration) {
		require.NoError(t, env.db.Model(&model.AuthFlow{}).Where("purpose = ?", model.AuthFlowPurposeLoginEmailTrust).
			Updates(map[string]any{"created_at": time.Now().Add(-d), "expires_at": time.Now().Add(30*time.Minute - d)}).Error)
	}
	age(20 * time.Minute)
	assert.False(t, asked(browser, "mail-hana"))
	common.LoginEmailCodeTrustMinutes = 15
	assert.True(t, asked(browser, "mail-hana"), "fewer minutes")
	common.LoginEmailCodeTrustMinutes = 0
	assert.True(t, asked(browser, "mail-hana"), "always a code")
	common.LoginEmailCodeTrustMinutes = 1440
	assert.False(t, asked(browser, "mail-hana"))
	age(31 * time.Minute)
	assert.True(t, asked(browser, "mail-hana"), "more minutes do not bring an old one back")
	common.LoginEmailCodeTrustMinutes = 30
	age(time.Minute)
	assert.False(t, asked(browser, "mail-hana"))

	// The address and the password.
	require.NoError(t, env.db.Model(user).Update("email", "hana-new@example.com").Error)
	assert.True(t, asked(browser, "mail-hana"), "another address")
	require.NoError(t, env.db.Model(user).Update("email", "").Error)
	assert.True(t, asked(browser, "mail-hana"), "no address any more")
	require.NoError(t, env.db.Model(user).Update("email", "hana@example.com").Error)
	assert.False(t, asked(browser, "mail-hana"))
	changed := model.User{Id: user.Id}
	require.NoError(t, env.db.First(&changed, user.Id).Error)
	changed.Password = "another-password"
	require.NoError(t, changed.Update(true))
	answer := browser.call(http.MethodPost, "/api/user/login", map[string]string{"username": "mail-hana", "password": "another-password"})
	assert.True(t, answer.Success && answer.Data.RequireVerification, "a new password: %s", answer.raw)

	// Without trust a finished sign-in sets no cookie.
	common.LoginEmailCodeTrustMinutes = 0
	strict := env.browser(t, 1, authGuardTestIP)
	middleware.ClearLoginEmailLimit(context.Background(), neighbour.Id)
	strict.signIn("mail-ian", "ian@example.com")
	assert.Empty(t, strict.trustCookies("/api/user/login"))
}

// A registration with an email code is as good as a sign-in with one.
func TestRegistrationWithAnEmailCodeTrustsTheBrowser(t *testing.T) {
	env := setupLoginEmailTest(t)
	common.EmailVerificationEnabled, common.RegisterEnabled = true, true
	register := func(browser *loginBrowser, name string) loginEmailAnswer {
		email := name + "@example.com"
		common.RegisterVerificationCodeWithKey(email, "246810", common.EmailVerificationPurpose)
		return browser.call(http.MethodPost, "/api/user/register", map[string]string{"username": name, "password": authGuardTestPassword, "email": email, "verification_code": "246810"})
	}
	for _, enabled := range []bool{true, false} {
		common.LoginEmailCodeEnabled = enabled
		name := fmt.Sprintf("newcomer%t", enabled)
		browser := env.browser(t, 0, authGuardTestIP)
		answer := register(browser, name)
		assert.JSONEq(t, `{"success":true,"message":""}`, answer.raw)
		assert.NotEmpty(t, browser.login(name).Data.AccessToken, "no second mail")
		var flows int64
		require.NoError(t, env.db.Model(&model.AuthFlow{}).Where("purpose = ?", model.AuthFlowPurposeLoginEmailTrust).Count(&flows).Error)
		assert.EqualValues(t, 1, flows, "one of the registration with the switch on, none with it off")
		if enabled {
			assert.True(t, env.browser(t, 0, authGuardTestIP).login(name).Data.RequireVerification, "another browser")
		}
	}

	// Without an address check at registration the address is not kept either.
	common.LoginEmailCodeEnabled, common.EmailVerificationEnabled = true, false
	browser := env.browser(t, 0, authGuardTestIP)
	require.True(t, register(browser, "unchecked").Success)
	assert.True(t, browser.login("unchecked").Data.RequireVerification)
}

// allowSettings makes the fixture ready to save settings.
func (env *loginEmailTest) allowSettings(t *testing.T) {
	t.Helper()
	require.NoError(t, env.db.AutoMigrate(&model.SystemTask{}, &model.SystemTaskLock{}))
	initManageUserAuthz(t, env.db)
}

func (env *loginEmailTest) put(t *testing.T, admin *model.User, body string) loginEmailAnswer {
	answer := loginEmailAnswer{raw: optionRequest(UpdateOption, http.MethodPut, "/api/option/", body, admin.Id, admin.Role).Body.String()}
	assert.NoError(t, common.UnmarshalJsonStr(answer.raw, &answer), answer.raw)
	return answer
}

// confirm repeats a save, a JSON object, with the code of the test email it was
// answered with.
func (env *loginEmailTest) confirm(t *testing.T, admin *model.User, body string, test loginEmailAnswer, code string) loginEmailAnswer {
	t.Helper()
	require.Equal(t, "MAIL_TEST_CODE_REQUIRED", test.Code, test.raw)
	return env.put(t, admin, fmt.Sprintf(`%s,"mail_test":{"flow_token":%q,"code":%q}}`, strings.TrimSuffix(body, "}"), test.Data.FlowToken, code))
}

func storedOption(t *testing.T, key string) string {
	t.Helper()
	value, err := model.GetStoredOptionValue(key)
	require.NoError(t, err)
	return value
}

// Nobody can turn the switch on, or change the mail settings while it is on,
// without having read a mail sent with exactly those settings.
// A mail server that accepts the connection and then says nothing holds a test
// email for the whole time limit. The way out, turning the switch off, must not
// wait for it.
func TestLoginEmailCodeCanBeTurnedOffWhileATestMailHangs(t *testing.T) {
	env := setupLoginEmailTest(t)
	root := createAuthGuardUser(t, env.db, "mail-root", "root@example.com", common.RoleRootUser)
	env.allowSettings(t)
	require.NoError(t, env.db.Save(&model.Option{Key: "LoginEmailCodeEnabled", Value: "true"}).Error)
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer silent.Close()
	common.SMTPPort = silent.Addr().(*net.TCPAddr).Port

	tested := make(chan loginEmailAnswer, 1)
	go func() { tested <- env.put(t, root, `{"key":"SMTPFrom","value":"other@example.com"}`) }()
	connection, err := silent.Accept()
	require.NoError(t, err)

	off := env.put(t, root, `{"key":"LoginEmailCodeEnabled","value":false}`)
	assert.True(t, off.Success, off.raw)
	assert.Equal(t, "false", storedOption(t, "LoginEmailCodeEnabled"))
	select {
	case answer := <-tested:
		t.Fatalf("the test email should still hang: %s", answer.raw)
	default:
	}
	require.NoError(t, connection.Close())
	assert.Contains(t, (<-tested).Message, "could not be sent")
	assert.Empty(t, storedOption(t, "SMTPFrom"))
}

func TestLoginEmailCodeSwitchNeedsWorkingMail(t *testing.T) {
	env := setupLoginEmailTest(t)
	common.LoginEmailCodeEnabled = false
	root := createAuthGuardUser(t, env.db, "mail-root", "", common.RoleRootUser)
	env.allowSettings(t)
	put := func(body string) loginEmailAnswer { return env.put(t, root, body) }
	stored := func(key string) string { return storedOption(t, key) }
	turnOn := []string{
		`{"key":"LoginEmailCodeEnabled","value":true}`,
		`{"key":"LoginEmailCodeEnabled","value":"true"}`,
		`{"options":[{"key":"LoginEmailCodeTrustMinutes","value":45},{"key":"LoginEmailCodeEnabled","value":true}]}`,
		`{"options":[{"key":"passkey.legacy_rp_ids","value":""},{"key":"LoginEmailCodeEnabled","value":true}]}`,
	}
	refused := func(why, message string) {
		t.Helper()
		for _, body := range turnOn {
			answer := put(body)
			assert.False(t, answer.Success, "%s: %s", why, body)
			assert.Contains(t, answer.Message, message, why)
		}
		assert.Empty(t, stored("LoginEmailCodeEnabled"), why)
		assert.Empty(t, stored("LoginEmailCodeTrustMinutes"), why)
		assert.False(t, common.LoginEmailCodeEnabled, why)
	}
	server, port := common.SMTPServer, common.SMTPPort
	common.SMTPServer = ""
	refused("no mail service", "No mail service is set up.")
	common.SMTPServer = server
	refused("no address", "Add an email address to your own account first")
	require.NoError(t, env.db.Model(root).Update("email", "root@example.com").Error)
	common.SMTPPort = 1
	refused("mail fails", "The test email to root@example.com could not be sent")
	common.SMTPPort = port
	assert.Zero(t, mailCount(env.mailbox, "root@example.com"))
	refused("nobody read the mail yet", "A test email with a code was sent to root@example.com.")
	assert.Equal(t, len(turnOn), mailCount(env.mailbox, "root@example.com"))
	for _, minutes := range []string{"-1", "1441", `"x"`, "1.5"} {
		assert.False(t, put(`{"key":"LoginEmailCodeTrustMinutes","value":`+minutes+`}`).Success, minutes)
	}

	body := turnOn[2]
	test := put(body)
	assert.Equal(t, "root@example.com", test.Data.Email, "a typing error in it has to be visible")
	code := env.mailbox.code(t, "root@example.com")
	assert.Equal(t, "MAIL_TEST_CODE_INVALID", env.confirm(t, root, body, test, otherCode(code)).Code)
	common.SMTPFrom = "sender-2@example.com"
	assert.Contains(t, env.confirm(t, root, body, test, code).Message, "This test email is no longer valid.", "other settings than those tested")
	common.SMTPFrom = "sender@example.com"
	require.NoError(t, env.db.Model(root).Update("email", "root-2@example.com").Error)
	assert.Contains(t, env.confirm(t, root, body, test, code).Message, "This test email is no longer valid.", "another address")
	require.NoError(t, env.db.Model(root).Update("email", "root@example.com").Error)
	assert.Empty(t, stored("LoginEmailCodeEnabled"))
	done := env.confirm(t, root, body, test, code)
	require.True(t, done.Success, done.raw)
	assert.Equal(t, "true", stored("LoginEmailCodeEnabled"))
	assert.True(t, common.LoginEmailCodeEnabled)
	assert.Equal(t, 45, common.LoginEmailCodeTrustMinutes)
	mails := mailCount(env.mailbox, "root@example.com")
	require.True(t, put(turnOn[0]).Success)
	assert.Equal(t, mails, mailCount(env.mailbox, "root@example.com"), "it is on already")

	// While it is on, new mail settings are tried before anything is saved,
	// whatever else is in the request.
	for _, body := range []string{
		`{"options":[{"key":"SMTPPort","value":1},{"key":"SMTPFrom","value":"other@example.com"}]}`,
		`{"options":[{"key":"SMTPPort","value":1},{"key":"passkey.legacy_rp_ids","value":""}]}`,
	} {
		broken := put(body)
		assert.False(t, broken.Success, body)
		assert.Contains(t, broken.Message, "mail settings are only saved after a test.")
	}
	assert.Equal(t, port, common.SMTPPort)
	assert.Empty(t, stored("SMTPPort"))
	assert.Equal(t, "sender@example.com", common.SMTPFrom)
	assert.Equal(t, map[string]any{"key": "SMTPPort"}, lastAuthGuardAudit(t, "option.mail_test").Params)
	body = `{"key":"SMTPFrom","value":"other@example.com"}`
	test = put(body)
	assert.Empty(t, stored("SMTPFrom"))
	require.True(t, env.confirm(t, root, body, test, env.mailbox.code(t, "root@example.com")).Success)
	assert.Equal(t, "other@example.com", stored("SMTPFrom"))
	mails = mailCount(env.mailbox, "root@example.com")
	require.True(t, put(body).Success)
	assert.Equal(t, mails, mailCount(env.mailbox, "root@example.com"), "nothing changes")

	common.SMTPPort = 1
	require.True(t, put(`{"key":"LoginEmailCodeEnabled","value":false}`).Success, "turning it off needs no mail")
	assert.False(t, common.LoginEmailCodeEnabled)
	require.True(t, put(`{"key":"SMTPPort","value":2}`).Success, "nor do mail settings while it is off")
	common.SMTPPort = port
}

// An administrator below root cannot get rid of the pause of privileged
// sign-ins, which his change of a trusted setting turned on, by having another
// change of his refused at that moment.
func TestRefusedMailSettingsKeepThePrivilegedSignInPause(t *testing.T) {
	env := setupLoginEmailTest(t)
	held, address, passkeys := common.PrivilegedSignInReviewRequired, system_setting.ServerAddress, *system_setting.GetPasskeySettings()
	t.Cleanup(func() {
		common.PrivilegedSignInReviewRequired, system_setting.ServerAddress = held, address
		*system_setting.GetPasskeySettings() = passkeys
	})
	common.PrivilegedSignInReviewRequired = false
	env.allowSettings(t)
	admin := createAuthGuardUser(t, env.db, "mail-admin", "admin@example.com", common.RoleAdminUser)
	require.NoError(t, model.UpdateOption("LoginEmailCodeEnabled", "true"))
	trust := `{"key":"ServerAddress","value":"https://other.example.com"}`

	// The other change is saved while the mail server takes its time to refuse
	// the test email.
	env.onMail(func(string) bool {
		assert.False(t, common.PrivilegedSignInReviewRequired, "nothing is in force before the test")
		assert.True(t, env.put(t, admin, trust).Success)
		return true
	})
	body := `{"key":"SMTPFrom","value":"other@example.com"}`
	test := env.put(t, admin, body)
	env.onMail(nil)
	assert.Equal(t, "MAIL_TEST_CODE_REQUIRED", test.Code, test.raw)
	common.SMTPPort = 1
	assert.False(t, env.put(t, admin, `{"key":"SMTPFrom","value":"third@example.com"}`).Success)
	assert.True(t, common.PrivilegedSignInReviewRequired)
	assert.Equal(t, "true", storedOption(t, model.PrivilegedSignInReviewOptionKey))
	assert.Equal(t, "sender@example.com", common.SMTPFrom)
}

// The list of allowed domains is read the way people type it. What could lock
// everybody out while the step is on is not saved, however it is typed.
func TestLoginEmailCodeSurvivesMistypedEmailRules(t *testing.T) {
	env := setupLoginEmailTest(t)
	common.LoginEmailCodeEnabled = false
	root := createAuthGuardUser(t, env.db, "mail-root", "100001@qq.com", common.RoleRootUser)
	createAuthGuardUser(t, env.db, "mail-mona", "100002@qq.com", common.RoleCommonUser)
	env.allowSettings(t)
	put := func(body string) loginEmailAnswer { return env.put(t, root, body) }
	asked := func(why string) {
		t.Helper()
		answer := env.browser(t, 0, authGuardTestIP).login("mail-mona")
		require.True(t, answer.Data.RequireVerification, answer.raw)
		assert.NotContains(t, answer.raw, "email_change_required", why)
	}
	turnOn := func(why string) {
		t.Helper()
		body := `{"key":"LoginEmailCodeEnabled","value":true}`
		answer := env.confirm(t, root, body, put(body), env.mailbox.code(t, "100001@qq.com"))
		require.True(t, answer.Success, "%s: %s", why, answer.raw)
	}

	// Lists that are in the database already, from before they were checked.
	common.EmailDomainRestrictionEnabled = true
	for _, list := range []string{"QQ.com", "@qq.com", "example.com, qq.com", "qq.com，foxmail.com", "qq.com;foxmail.com", "例子, qq.com"} {
		require.NoError(t, model.UpdateOption("LoginEmailCodeEnabled", "false"))
		require.NoError(t, model.UpdateOption("EmailDomainWhitelist", list))
		turnOn(list)
		asked(list)
	}

	// Saved now: in one form, and not at all if an entry is no domain.
	require.True(t, put(`{"key":"EmailDomainWhitelist","value":" @QQ.com；Example.com，qq.com\nfoxmail.com "}`).Success)
	assert.Equal(t, "qq.com,example.com,foxmail.com", storedOption(t, "EmailDomainWhitelist"))
	mistyped := put(`{"key":"EmailDomainWhitelist","value":"qq.com,mona@qq.com,qq。com"}`)
	assert.Equal(t, "These entries are not email domains: mona@qq.com, qq。com. Enter one domain per line, for example example.com.", mistyped.Message)
	refused := func(body, message string) {
		t.Helper()
		answer := put(body)
		assert.False(t, answer.Success, body)
		assert.Contains(t, answer.Message, message, body)
	}
	refused(`{"options":[{"key":"EmailDomainRestrictionEnabled","value":true},{"key":"EmailDomainWhitelist","value":"mona@qq.com"}]}`, "These entries are not email domains: mona@qq.com.")
	empty, own := "the list of allowed domains is empty", "do not accept your own address 100001@qq.com"
	refused(`{"key":"EmailDomainWhitelist","value":""}`, empty)
	refused(`{"options":[{"key":"EmailDomainWhitelist","value":""},{"key":"EmailDomainRestrictionEnabled","value":true}]}`, "Enter the allowed email domains first.")
	refused(`{"key":"EmailDomainWhitelist","value":"qq.con"}`, own)
	assert.Equal(t, "qq.com,example.com,foxmail.com", storedOption(t, "EmailDomainWhitelist"))
	asked("after refused rules")
	require.True(t, put(`{"key":"EmailDomainWhitelist","value":"qq.com"}`).Success)

	// The same rules first, the switch second.
	require.NoError(t, model.UpdateOption("LoginEmailCodeEnabled", "false"))
	mails := mailCount(env.mailbox, "100001@qq.com")
	require.True(t, put(`{"key":"EmailDomainWhitelist","value":"qq.con"}`).Success)
	refused(`{"key":"LoginEmailCodeEnabled","value":true}`, own)
	require.NoError(t, model.UpdateOption("EmailDomainWhitelist", ""))
	refused(`{"key":"LoginEmailCodeEnabled","value":true}`, empty)
	require.True(t, put(`{"key":"EmailDomainRestrictionEnabled","value":false}`).Success)
	require.NoError(t, env.db.Model(root).Update("email", "letters@qq.com").Error)
	require.True(t, put(`{"key":"EmailQQNumericOnlyEnabled","value":true}`).Success)
	refused(`{"key":"LoginEmailCodeEnabled","value":true}`, "do not accept your own address letters@qq.com")
	assert.Equal(t, mails, mailCount(env.mailbox, "100001@qq.com"), "no mail for a refused change")

	// With a stronger second step the rules cannot lock the administrator out.
	require.NoError(t, env.db.Create(&model.TwoFA{UserId: root.Id, Secret: "JBSWY3DPEHPK3PXP", IsEnabled: true}).Error)
	assert.Equal(t, "MAIL_TEST_CODE_REQUIRED", put(`{"key":"LoginEmailCodeEnabled","value":true}`).Code)
}
