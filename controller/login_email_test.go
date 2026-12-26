package controller

import (
	"bytes"
	"context"
	"fmt"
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
// database, the switch on for 30 minutes, no captcha, and a mail server.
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
	t.Cleanup(func() {
		common.LoginEmailCodeEnabled, common.LoginEmailCodeTrustMinutes, common.EmailVerificationEnabled, common.RegisterEnabled = enabled, minutes, verification, register
		common.OptionMap = optionMap
	})
	require.NoError(t, env.db.AutoMigrate(&model.NoticePopupAck{}))
	env.db.Logger = logger.Default.LogMode(logger.Silent)
	common.LoginCaptchaEnabled = false
	common.LoginEmailCodeEnabled, common.LoginEmailCodeTrustMinutes = true, 30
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
		node.POST("/api/user/login/verify", VerifyLogin)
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
		Email         string `json:"email"`
		EmailRequired bool   `json:"email_required"`
		ExpiresAt     int64  `json:"expires_at"`
		ResendAt      int64  `json:"resend_at"`
		RetryAfter    int64  `json:"retry_after"`
		AttemptsLeft  int    `json:"attempts_left"`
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
	return browser.call(http.MethodPost, "/api/user/login/verify", map[string]string{"flow_token": flow, "method": "email", "code": code})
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
			"with-address": `[{"method":"email","available":true,"email":"***@example.com"}]`,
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
	assert.Equal(t, "***@example.com", sent.Data.Email)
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
	atOnce := func(request func(browser *loginBrowser) loginEmailAnswer) map[string]int {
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

	flow := browser.challenge("mail-ben")
	sends := atOnce(func(browser *loginBrowser) loginEmailAnswer { return browser.send(flow, "") })
	assert.Equal(t, 1, sends["success"], sends)
	assert.Equal(t, 1, mailCount(env.mailbox, "ben@example.com"))
	code := env.mailbox.code(t, "ben@example.com")
	guesses := atOnce(func(browser *loginBrowser) loginEmailAnswer { return browser.verify(flow, otherCode(code)) })
	assert.Equal(t, map[string]int{"LOGIN_EMAIL_CODE_INVALID": 4, "AUTH_FLOW_INVALID": 28}, guesses)
	assert.Len(t, authGuardAudits(t, "user.login_email_failed"), 5, "guesses that were compared")
	assert.Equal(t, "AUTH_FLOW_INVALID", browser.verify(flow, code).Code)
	assert.Zero(t, sessionCount(t, user.Id))

	flow = browser.challenge("mail-ben")
	require.True(t, browser.send(flow, "").Success)
	code = env.mailbox.code(t, "ben@example.com")
	wins := atOnce(func(browser *loginBrowser) loginEmailAnswer { return browser.verify(flow, code) })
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
	assert.Equal(t, "***@example.com", changed.Data.Email)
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

// Nobody can turn the switch on, or break the mail settings while it is on,
// with one request that would lock the users out.
func TestLoginEmailCodeSwitchNeedsWorkingMail(t *testing.T) {
	env := setupLoginEmailTest(t)
	common.LoginEmailCodeEnabled = false
	root := createAuthGuardUser(t, env.db, "mail-root", "", common.RoleRootUser)
	require.NoError(t, env.db.AutoMigrate(&model.SystemTask{}))
	router := gin.New()
	router.PUT("/api/option/", func(c *gin.Context) {
		c.Set("id", root.Id)
		c.Set("role", common.RoleRootUser)
	}, UpdateOption)
	put := func(body string) loginEmailAnswer {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPut, "/api/option/", strings.NewReader(body)))
		answer := loginEmailAnswer{raw: recorder.Body.String()}
		require.NoError(t, common.UnmarshalJsonStr(answer.raw, &answer), answer.raw)
		return answer
	}
	stored := func(key string) string {
		value, err := model.GetStoredOptionValue(key)
		require.NoError(t, err)
		return value
	}
	turnOn := []string{
		`{"key":"LoginEmailCodeEnabled","value":true}`,
		`{"key":"LoginEmailCodeEnabled","value":"true"}`,
		`{"options":[{"key":"LoginEmailCodeTrustMinutes","value":45},{"key":"LoginEmailCodeEnabled","value":true}]}`,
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
	turnOn = []string{`{"options":[{"key":"SMTPServer","value":"mail.example.com"},{"key":"LoginEmailCodeEnabled","value":true}]}`}
	refused("with other mail settings", "Save the mail settings first")
	assert.Empty(t, stored("SMTPServer"))
	assert.Zero(t, mailCount(env.mailbox, "root@example.com"))
	for _, minutes := range []string{"-1", "1441", `"x"`, "1.5"} {
		assert.False(t, put(`{"key":"LoginEmailCodeTrustMinutes","value":`+minutes+`}`).Success, minutes)
	}

	require.True(t, put(`{"options":[{"key":"LoginEmailCodeTrustMinutes","value":45},{"key":"LoginEmailCodeEnabled","value":true}]}`).Success)
	assert.Equal(t, "true", stored("LoginEmailCodeEnabled"))
	assert.True(t, common.LoginEmailCodeEnabled)
	assert.Equal(t, 45, common.LoginEmailCodeTrustMinutes)
	assert.Equal(t, 1, mailCount(env.mailbox, "root@example.com"))
	require.True(t, put(`{"key":"LoginEmailCodeEnabled","value":true}`).Success)
	assert.Equal(t, 1, mailCount(env.mailbox, "root@example.com"), "it is on already")

	// While it is on, mail settings that cannot send are put back.
	common.OptionMap["SMTPPort"], common.OptionMap["SMTPFrom"] = fmt.Sprint(port), common.SMTPFrom
	broken := put(`{"options":[{"key":"SMTPPort","value":1},{"key":"SMTPFrom","value":"other@example.com"}]}`)
	assert.False(t, broken.Success)
	assert.Contains(t, broken.Message, "The previous settings are back.")
	assert.Equal(t, port, common.SMTPPort)
	assert.Equal(t, fmt.Sprint(port), stored("SMTPPort"))
	assert.Equal(t, "sender@example.com", common.SMTPFrom)
	require.True(t, put(`{"key":"SMTPFrom","value":"other@example.com"}`).Success)
	assert.Equal(t, "other@example.com", stored("SMTPFrom"))
	assert.Equal(t, 2, mailCount(env.mailbox, "root@example.com"))

	common.SMTPPort = 1
	require.True(t, put(`{"key":"LoginEmailCodeEnabled","value":false}`).Success, "turning it off needs no mail")
	assert.False(t, common.LoginEmailCodeEnabled)
	require.True(t, put(`{"key":"SMTPPort","value":2}`).Success, "nor do mail settings while it is off")
	common.SMTPPort = port
}
