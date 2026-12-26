package controller

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/oauth"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"github.com/fxamacker/cbor/v2"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/pquerna/otp/totp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func newSecurityLoginPasskey(t *testing.T, userID int) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	credentialID := sha256.Sum256(elliptic.Marshal(key.Curve, key.X, key.Y))
	publicKey, err := cbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: key.X.FillBytes(make([]byte, 32)), -3: key.Y.FillBytes(make([]byte, 32))})
	require.NoError(t, err)
	require.NoError(t, model.DB.Create(&model.PasskeyCredential{
		UserID: userID, CredentialID: base64.StdEncoding.EncodeToString(credentialID[:]), PublicKey: base64.StdEncoding.EncodeToString(publicKey),
		UserPresent: true, UserVerified: true,
	}).Error)
	return key
}

func beginSecurityLoginPasskey(t *testing.T, parentToken string) (string, string) {
	t.Helper()
	body, err := common.Marshal(map[string]string{"flow_token": parentToken})
	require.NoError(t, err)
	response := securityEnrollmentRequest("POST", "/api/user/login/passkey/begin", string(body), "", service.AuthIdentity{}, LoginPasskeyBegin)
	var result struct {
		Success bool `json:"success"`
		Data    struct {
			FlowToken string `json:"flow_token"`
			Options   struct {
				PublicKey struct {
					Challenge        string `json:"challenge"`
					UserVerification string `json:"userVerification"`
				} `json:"publicKey"`
			} `json:"options"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
	require.True(t, result.Success, response.Body.String())
	require.Equal(t, "required", result.Data.Options.PublicKey.UserVerification)
	return result.Data.FlowToken, result.Data.Options.PublicKey.Challenge
}

func TestSecurityLoginCodeCompletesOnce(t *testing.T) {
	for _, test := range []struct {
		path   string
		backup bool
	}{{"/api/user/login/verify", false}, {"/api/user/login/2fa", false}, {"/api/user/login/verify", true}} {
		t.Run(fmt.Sprintf("%s/backup=%t", test.path, test.backup), func(t *testing.T) {
			user, _ := setupSecurityEnrollmentTest(t)
			factor := &model.TwoFA{UserId: user.Id, Secret: "JBSWY3DPEHPK3PXP", IsEnabled: true}
			require.NoError(t, model.DB.Create(factor).Error)
			challenge, err := service.StartLoginVerification(user, "password", nil)
			require.NoError(t, err)
			require.NotNil(t, challenge)
			code, err := totp.GenerateCode(factor.Secret, time.Now())
			require.NoError(t, err)
			if test.backup {
				code = "ABCD-1234"
				hash, err := common.HashBackupCode(code)
				require.NoError(t, err)
				require.NoError(t, model.DB.Create(&model.TwoFABackupCode{UserId: user.Id, CodeHash: hash}).Error)
			}
			body, err := common.Marshal(map[string]string{"flow_token": challenge.FlowToken, "code": code})
			require.NoError(t, err)
			router := gin.New()
			router.POST("/api/user/login/verify", VerifyLogin)
			router.POST("/api/user/login/2fa", Verify2FALogin)
			for attempt := range 2 {
				response := httptest.NewRecorder()
				router.ServeHTTP(response, httptest.NewRequest("POST", test.path, strings.NewReader(string(body))))
				var result securityEnrollmentResponse
				require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
				assert.Equal(t, attempt == 0, result.Success, response.Body.String())
				if attempt == 0 {
					var bundle service.AuthBundle
					require.NoError(t, common.Unmarshal(result.Data, &bundle))
					assert.NotEmpty(t, bundle.AccessToken)
					assert.Equal(t, "password", bundle.Session.LoginMethod)
					assert.NotEmpty(t, response.Header().Values("Set-Cookie"))
				} else {
					assert.Empty(t, response.Header().Values("Set-Cookie"))
				}
			}
			count, err := model.CountActiveUserSessions(user.Id, time.Now().Unix())
			require.NoError(t, err)
			assert.EqualValues(t, 2, count)
		})
	}
}

func TestSecurityLoginRejectsChangedOrExpiredAuthorization(t *testing.T) {
	for _, change := range []string{"expired", "disabled user", "auth version", "factor removed", "factor locked", "legacy flow", "wrong method", "other purpose"} {
		t.Run(change, func(t *testing.T) {
			user, _ := setupSecurityEnrollmentTest(t)
			factor := &model.TwoFA{UserId: user.Id, Secret: "JBSWY3DPEHPK3PXP", IsEnabled: true}
			require.NoError(t, model.DB.Create(factor).Error)
			challenge, err := service.StartLoginVerification(user, "password", nil)
			require.NoError(t, err)
			method := "2fa"
			switch change {
			case "expired":
				require.NoError(t, model.DB.Model(&model.AuthFlow{}).Where("purpose = ?", model.AuthFlowPurposeLoginVerification).Update("expires_at", time.Now().Add(-time.Minute)).Error)
			case "disabled user":
				require.NoError(t, model.DB.Model(user).Update("status", common.UserStatusDisabled).Error)
			case "auth version":
				require.NoError(t, model.DB.Model(user).Update("auth_version", user.AuthVersion+1).Error)
			case "factor removed":
				require.NoError(t, model.DB.Delete(factor).Error)
			case "factor locked":
				require.NoError(t, model.DB.Model(factor).Update("locked_until", time.Now().Add(time.Minute)).Error)
			case "legacy flow":
				require.NoError(t, model.DB.Model(&model.AuthFlow{}).Where("purpose = ?", model.AuthFlowPurposeLoginVerification).Update("purpose", model.AuthFlowPurposeTwoFALogin).Error)
			case "wrong method":
				method = "password"
			case "other purpose":
				require.NoError(t, model.DB.Model(&model.AuthFlow{}).Where("purpose = ?", model.AuthFlowPurposeLoginVerification).Update("purpose", model.AuthFlowPurposeSecurityProof).Error)
			}
			code, err := totp.GenerateCode(factor.Secret, time.Now())
			require.NoError(t, err)
			body, err := common.Marshal(map[string]string{"flow_token": challenge.FlowToken, "code": code, "method": method})
			require.NoError(t, err)
			response := securityEnrollmentRequest("POST", "/api/user/login/verify", string(body), "", service.AuthIdentity{}, VerifyLogin)
			var result securityEnrollmentResponse
			require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
			assert.False(t, result.Success, change)
			assert.Empty(t, response.Header().Values("Set-Cookie"))
			count, err := model.CountActiveUserSessions(user.Id, time.Now().Unix())
			require.NoError(t, err)
			assert.EqualValues(t, 1, count)
		})
	}
}

func TestSecurityLoginPasskeyDoesNotRequireAdditionalTwoFA(t *testing.T) {
	for _, direct := range []bool{false, true} {
		t.Run(fmt.Sprintf("direct=%t", direct), func(t *testing.T) {
			user, _ := setupSecurityEnrollmentTest(t)
			key := newSecurityLoginPasskey(t, user.Id)
			require.NoError(t, model.DB.Create(&model.TwoFA{UserId: user.Id, Secret: "JBSWY3DPEHPK3PXP", IsEnabled: true}).Error)
			for _, verified := range []bool{false, true} {
				var flowToken, challenge, parentToken string
				if direct {
					response := securityEnrollmentRequest("POST", "/api/user/passkey/login/begin", "", "", service.AuthIdentity{}, PasskeyLoginBegin)
					var result struct {
						Data struct {
							FlowToken string `json:"flow_token"`
							Options   struct {
								PublicKey struct {
									Challenge        string `json:"challenge"`
									UserVerification string `json:"userVerification"`
								} `json:"publicKey"`
							} `json:"options"`
						} `json:"data"`
					}
					require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
					require.Equal(t, "required", result.Data.Options.PublicKey.UserVerification)
					flowToken, challenge = result.Data.FlowToken, result.Data.Options.PublicKey.Challenge
				} else {
					pending, err := service.StartLoginVerification(user, "oauth:github", nil)
					require.NoError(t, err)
					parentToken = pending.FlowToken
					flowToken, challenge = beginSecurityLoginPasskey(t, parentToken)
				}
				var assertion map[string]any
				require.NoError(t, common.Unmarshal(securityPasskeyResponse(t, key, challenge, false, 0, verified), &assertion))
				if direct {
					response, ok := assertion["response"].(map[string]any)
					require.True(t, ok)
					response["userHandle"] = base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprint(user.Id)))
				}
				payload := map[string]any{"flow_token": flowToken, "credential": assertion}
				handler, path := PasskeyLoginFinish, "/api/user/passkey/login/finish"
				if !direct {
					payload["flow_token"], payload["passkey_flow_token"] = parentToken, flowToken
					handler, path = LoginPasskeyFinish, "/api/user/login/passkey/finish"
				}
				body, err := common.Marshal(payload)
				require.NoError(t, err)
				router := gin.New()
				router.POST(path, handler)
				response := httptest.NewRecorder()
				router.ServeHTTP(response, httptest.NewRequest("POST", path, strings.NewReader(string(body))))
				var result securityEnrollmentResponse
				require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
				require.Equal(t, verified, result.Success, response.Body.String())
				if verified {
					var bundle service.AuthBundle
					require.NoError(t, common.Unmarshal(result.Data, &bundle))
					assert.NotEmpty(t, bundle.AccessToken)
				} else {
					assert.Empty(t, response.Header().Values("Set-Cookie"))
				}
			}
		})
	}
}

func TestSecurityLoginPasskeyConcurrentCompletionCreatesOneSession(t *testing.T) {
	user, _ := setupSecurityEnrollmentTest(t)
	key := newSecurityLoginPasskey(t, user.Id)
	pending, err := service.StartLoginVerification(user, "password", nil)
	require.NoError(t, err)
	requests := make([]string, 2)
	for index := range requests {
		token, challenge := beginSecurityLoginPasskey(t, pending.FlowToken)
		body, err := common.Marshal(map[string]any{
			"flow_token": pending.FlowToken, "passkey_flow_token": token,
			"credential": securityPasskeyResponse(t, key, challenge, false, 0),
		})
		require.NoError(t, err)
		requests[index] = string(body)
	}
	start := make(chan struct{})
	responses := make(chan *httptest.ResponseRecorder, 2)
	var workers sync.WaitGroup
	for _, body := range requests {
		workers.Go(func() {
			<-start
			responses <- securityEnrollmentRequest("POST", "/api/user/login/passkey/finish", body, "", service.AuthIdentity{}, LoginPasskeyFinish)
		})
	}
	close(start)
	workers.Wait()
	close(responses)
	successes := 0
	for response := range responses {
		var result securityEnrollmentResponse
		require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
		if result.Success {
			successes++
		}
	}
	assert.Equal(t, 1, successes)
	count, err := model.CountActiveUserSessions(user.Id, time.Now().Unix())
	require.NoError(t, err)
	assert.EqualValues(t, 2, count)
}

func TestSecurityLoginSessionFailureRollsBackChallengeConsumption(t *testing.T) {
	user, _ := setupSecurityEnrollmentTest(t)
	key := newSecurityLoginPasskey(t, user.Id)
	pending, err := service.StartLoginVerification(user, "password", nil)
	require.NoError(t, err)
	require.NoError(t, model.DB.Callback().Create().Before("gorm:create").Register("login_session_failure", func(tx *gorm.DB) {
		if tx.Statement.Table == "user_sessions" {
			tx.AddError(errors.New("private session creation failure"))
		}
	}))
	t.Cleanup(func() { _ = model.DB.Callback().Create().Remove("login_session_failure") })
	for _, fail := range []bool{true, false} {
		token, challenge := beginSecurityLoginPasskey(t, pending.FlowToken)
		body, err := common.Marshal(map[string]any{"flow_token": pending.FlowToken, "passkey_flow_token": token, "credential": securityPasskeyResponse(t, key, challenge, false, 0)})
		require.NoError(t, err)
		response := securityEnrollmentRequest("POST", "/api/user/login/passkey/finish", string(body), "", service.AuthIdentity{}, LoginPasskeyFinish)
		var result securityEnrollmentResponse
		require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
		assert.Equal(t, !fail, result.Success, response.Body.String())
		if fail {
			assert.Empty(t, response.Header().Values("Set-Cookie"))
			assert.NotContains(t, response.Body.String(), "private")
			_, err = model.GetAuthFlow(pending.FlowToken, model.AuthFlowMatch{Purpose: model.AuthFlowPurposeLoginVerification})
			require.NoError(t, err, "a failed session transaction must leave the parent challenge usable")
			require.NoError(t, model.DB.Callback().Create().Remove("login_session_failure"))
		}
	}
	count, err := model.CountActiveUserSessions(user.Id, time.Now().Unix())
	require.NoError(t, err)
	assert.EqualValues(t, 2, count)
}

func TestSecurityLoginFactorStateDoesNotAddPasswordLoginQueries(t *testing.T) {
	user, _ := setupSecurityEnrollmentTest(t)
	newSecurityLoginPasskey(t, user.Id)
	previousPasswordLogin := common.PasswordLoginEnabled
	common.PasswordLoginEnabled = true
	t.Cleanup(func() { common.PasswordLoginEnabled = previousPasswordLogin })
	queries := 0
	require.NoError(t, model.DB.Callback().Query().After("gorm:query").Register("login_query_count", func(tx *gorm.DB) {
		if !tx.DryRun {
			queries++
		}
	}))
	t.Cleanup(func() { _ = model.DB.Callback().Query().Remove("login_query_count") })
	state, err := model.GetUserVerificationState(user.Id)
	require.NoError(t, err)
	assert.True(t, state.HasPassword)
	assert.True(t, state.HasPasskey)
	assert.False(t, state.HasTwoFA)
	assert.Equal(t, 1, queries, "factor availability must be one database round trip")
	queries = 0
	response := securityEnrollmentRequest("POST", "/api/user/login", `{"username":"enrollment-user","password":"enrollment-password"}`, "", service.AuthIdentity{}, Login)
	assert.Contains(t, response.Body.String(), `"require_verification":true`)
	assert.Equal(t, 2, queries, "only the existing credential lookup and the replacement factor-state lookup run before the challenge")
}

type boundLoginOAuthProvider struct {
	authFlowTestOAuthProvider
	userID int
}

func (*boundLoginOAuthProvider) IsUserIDTaken(string) bool    { return true }
func (*boundLoginOAuthProvider) ProviderUserIDColumn() string { return "github_id" }
func (provider *boundLoginOAuthProvider) FillUserByProviderID(user *model.User, _ string) error {
	return model.DB.First(user, provider.userID).Error
}

func TestSecurityLoginAllPrimaryTransportsRequireAdditionalVerification(t *testing.T) {
	for _, name := range []string{"oauth", "custom oauth", "wechat", "telegram", "oauth, email code", "custom oauth, email code", "wechat, email code", "telegram, email code"} {
		t.Run(name, func(t *testing.T) {
			transport, byEmail := strings.CutSuffix(name, ", email code")
			var user *model.User
			var telegram *telegramOAuthFixture
			if transport == "telegram" {
				telegram = setupTelegramOAuthTest(t)
				user = telegram.user
			} else {
				user, _ = setupSecurityEnrollmentTest(t)
			}
			methods := []service.VerificationMethodOption{{Method: "passkey", Available: true}}
			if byEmail {
				methods = []service.VerificationMethodOption{{Method: "email", Available: true, EmailRequired: true}}
				require.NoError(t, model.DB.Model(user).Update("email", "").Error)
				enabled, qqNumber := common.LoginEmailCodeEnabled, common.EmailQQNumericOnlyEnabled
				common.LoginEmailCodeEnabled, common.EmailQQNumericOnlyEnabled = true, false
				t.Cleanup(func() { common.LoginEmailCodeEnabled, common.EmailQQNumericOnlyEnabled = enabled, qqNumber })
			} else {
				newSecurityLoginPasskey(t, user.Id)
			}
			var response *httptest.ResponseRecorder
			switch transport {
			case "telegram":
				require.NoError(t, model.DB.Model(user).Update("telegram_id", "42").Error)
				state, code := telegram.authorization(t, "login", service.AuthIdentity{}, "", telegramIdentityClaims(42))
				response = telegram.callback(state, code, service.AuthIdentity{})
			case "wechat":
				require.NoError(t, model.DB.Model(user).Update("wechat_id", "bound-wechat").Error)
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					assert.Equal(t, "wechat-code", r.URL.Query().Get("code"))
					_, _ = w.Write([]byte(`{"success":true,"data":"bound-wechat"}`))
				}))
				t.Cleanup(upstream.Close)
				previousEnabled, previousAddress := common.WeChatAuthEnabled, common.WeChatServerAddress
				common.WeChatAuthEnabled, common.WeChatServerAddress = true, upstream.URL
				t.Cleanup(func() { common.WeChatAuthEnabled, common.WeChatServerAddress = previousEnabled, previousAddress })
				response = securityEnrollmentRequest("GET", "/api/oauth/wechat?code=wechat-code", "", "", service.AuthIdentity{}, WeChatAuth)
			default:
				const slug = "unified-login-test"
				if transport == "custom oauth" {
					upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						w.Header().Set("Content-Type", "application/json")
						if r.URL.Path == "/token" {
							_, _ = w.Write([]byte(`{"access_token":"provider-token","token_type":"Bearer"}`))
							return
						}
						_, _ = w.Write([]byte(`{"sub":"bound-custom","name":"User"}`))
					}))
					t.Cleanup(upstream.Close)
					oauth.RegisterCustom(slug, oauth.NewGenericOAuthProvider(&model.CustomOAuthProvider{
						Id: 42, Slug: slug, Name: "Custom login", Enabled: true, ClientId: "client", ClientSecret: "secret", UserIdField: "sub",
						TokenEndpoint: upstream.URL + "/token", UserInfoEndpoint: upstream.URL + "/userinfo",
					}))
					require.NoError(t, model.DB.Create(&model.UserOAuthBinding{UserId: user.Id, ProviderId: 42, ProviderUserId: "bound-custom"}).Error)
				} else {
					oauth.Register(slug, &boundLoginOAuthProvider{userID: user.Id})
				}
				t.Cleanup(func() { oauth.Unregister(slug) })
				token, _, err := model.CreateAuthFlow(model.AuthFlowCreate{Purpose: model.AuthFlowPurposeOAuth, Provider: slug, Intent: model.AuthFlowIntentLogin, Payload: `{}`, ExpiresAt: time.Now().Add(time.Minute)})
				require.NoError(t, err)
				router := gin.New()
				router.GET("/api/oauth/:provider", HandleOAuth)
				response = httptest.NewRecorder()
				router.ServeHTTP(response, httptest.NewRequest("GET", "/api/oauth/"+slug+"?state="+token+"&code=provider-code", nil))
			}
			var result struct {
				Success bool                   `json:"success"`
				Data    service.LoginChallenge `json:"data"`
			}
			require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
			require.True(t, result.Success, response.Body.String())
			assert.True(t, result.Data.RequireVerification)
			assert.Equal(t, methods, result.Data.Methods)
			assert.NotEmpty(t, result.Data.FlowToken)
			assert.Empty(t, response.Header().Values("Set-Cookie"))
			count, err := model.CountActiveUserSessions(user.Id, time.Now().Unix())
			require.NoError(t, err)
			assert.EqualValues(t, 1, count)
		})
	}
}

func TestSecurityLoginPasskeyCannotCompleteAnotherChallenge(t *testing.T) {
	for _, otherUser := range []bool{false, true} {
		t.Run(fmt.Sprintf("other-user=%t", otherUser), func(t *testing.T) {
			user, _ := setupSecurityEnrollmentTest(t)
			key := newSecurityLoginPasskey(t, user.Id)
			first, err := service.StartLoginVerification(user, "password", nil)
			require.NoError(t, err)
			passkeyToken, challenge := beginSecurityLoginPasskey(t, first.FlowToken)
			if otherUser {
				user = &model.User{Username: "other-login", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AffCode: "other-login", AuthVersion: 1}
				require.NoError(t, model.DB.Create(user).Error)
				newSecurityLoginPasskey(t, user.Id)
			}
			second, err := service.StartLoginVerification(user, "password", nil)
			require.NoError(t, err)
			body, err := common.Marshal(map[string]any{"flow_token": second.FlowToken, "passkey_flow_token": passkeyToken, "credential": securityPasskeyResponse(t, key, challenge, false, 0)})
			require.NoError(t, err)
			response := securityEnrollmentRequest("POST", "/api/user/login/passkey/finish", string(body), "", service.AuthIdentity{}, LoginPasskeyFinish)
			var result securityEnrollmentResponse
			require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
			assert.False(t, result.Success)
			assert.Empty(t, response.Header().Values("Set-Cookie"))
			var count int64
			require.NoError(t, model.DB.Model(&model.UserSession{}).Count(&count).Error)
			assert.EqualValues(t, 1, count)
		})
	}
}

func TestSecurityLoginPasskeyCanManageTwoFAWithScopedProofs(t *testing.T) {
	for _, scope := range []string{service.VerificationScopeTwoFADisable, service.VerificationScopeTwoFABackupCodes} {
		t.Run(scope, func(t *testing.T) {
			user, identity := setupSecurityEnrollmentTest(t)
			key := newSecurityLoginPasskey(t, user.Id)
			require.NoError(t, model.DB.Create(&model.TwoFA{UserId: user.Id, Secret: "JBSWY3DPEHPK3PXP", IsEnabled: true}).Error)
			hash, err := common.HashBackupCode("ABCD-1234")
			require.NoError(t, err)
			require.NoError(t, model.DB.Create(&model.TwoFABackupCode{UserId: user.Id, CodeHash: hash}).Error)
			if scope == service.VerificationScopeTwoFABackupCodes {
				_, err := service.VerifySecurityInput(identity, service.VerificationInput{Scope: scope, Method: "2fa", Code: "ABCD-1234"})
				assert.ErrorIs(t, err, service.ErrVerificationFailed)
				remaining, err := model.GetUnusedBackupCodeCount(user.Id)
				require.NoError(t, err)
				assert.Equal(t, 1, remaining, "backup codes cannot authorize generating replacement backup codes")
			}
			beginBody, err := common.Marshal(map[string]string{"scope": scope})
			require.NoError(t, err)
			response := securityEnrollmentRequest("POST", "/api/user/passkey/verify/begin", string(beginBody), "", identity, PasskeyVerifyBegin)
			var started struct {
				Success bool `json:"success"`
				Data    struct {
					FlowToken string `json:"flow_token"`
					Options   struct {
						PublicKey struct {
							Challenge        string `json:"challenge"`
							UserVerification string `json:"userVerification"`
						} `json:"publicKey"`
					} `json:"options"`
				} `json:"data"`
			}
			require.NoError(t, common.Unmarshal(response.Body.Bytes(), &started))
			require.True(t, started.Success, response.Body.String())
			assert.Equal(t, "required", started.Data.Options.PublicKey.UserVerification)
			finish, err := common.Marshal(passkeyFinishRequest{FlowToken: started.Data.FlowToken, Credential: securityPasskeyResponse(t, key, started.Data.Options.PublicKey.Challenge, false, 0)})
			require.NoError(t, err)
			response = securityEnrollmentRequest("POST", "/api/user/passkey/verify/finish", string(finish), "", identity, PasskeyVerifyFinish)
			var result securityEnrollmentResponse
			require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
			require.True(t, result.Success, response.Body.String())
			var proof service.SecurityProof
			require.NoError(t, common.Unmarshal(result.Data, &proof))
			handler, path := Disable2FA, "/api/user/2fa/disable"
			if scope == service.VerificationScopeTwoFABackupCodes {
				handler, path = RegenerateBackupCodes, "/api/user/2fa/backup_codes"
				response = securityEnrollmentRequest("POST", "/api/user/2fa/disable", `{}`, proof.ProofToken, identity, Disable2FA)
				assert.Contains(t, response.Body.String(), "SECURITY_PROOF_SCOPE_MISMATCH")
			}
			response = securityEnrollmentRequest("POST", path, `{}`, proof.ProofToken, identity, handler)
			require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
			require.True(t, result.Success, response.Body.String())
			stored, err := model.GetUserById(user.Id, false)
			require.NoError(t, err)
			assert.Equal(t, identity.UserAuthVersion+1, stored.AuthVersion)
			_, err = model.GetPasskeyByUserID(user.Id)
			require.NoError(t, err, "managing 2FA must retain the alternative Passkey factor")
			factor, err := model.GetTwoFAByUserId(user.Id)
			require.NoError(t, err)
			if scope == service.VerificationScopeTwoFADisable {
				assert.Nil(t, factor)
			} else {
				require.NotNil(t, factor)
				assert.True(t, factor.IsEnabled)
				assert.Contains(t, string(result.Data), "backup_codes")
			}
			response = securityEnrollmentRequest("POST", path, `{}`, proof.ProofToken, identity, handler)
			require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
			assert.False(t, result.Success, "the proof cannot authorize a second mutation")
		})
	}
}

func TestSecurityLoginRegisteredPasskeyRequiresUserVerification(t *testing.T) {
	for _, verified := range []bool{false, true} {
		t.Run(fmt.Sprintf("verified=%t", verified), func(t *testing.T) {
			user, identity := setupSecurityEnrollmentTest(t)
			key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			require.NoError(t, err)
			proof := issueSecurityEnrollmentProof(t, identity, service.VerificationOperation{Scope: service.VerificationScopePasskeyRegister}, service.VerificationMethodPassword)
			response := securityEnrollmentRequest("POST", "/api/user/passkey/register/begin", "", proof, identity, PasskeyRegisterBegin)
			var result struct {
				Success bool `json:"success"`
				Data    struct {
					FlowToken string `json:"flow_token"`
					Options   struct {
						PublicKey struct {
							Challenge              string `json:"challenge"`
							AuthenticatorSelection struct {
								UserVerification string `json:"userVerification"`
							} `json:"authenticatorSelection"`
						} `json:"publicKey"`
					} `json:"options"`
				} `json:"data"`
			}
			require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
			require.True(t, result.Success, response.Body.String())
			assert.Equal(t, "required", result.Data.Options.PublicKey.AuthenticatorSelection.UserVerification)
			body, err := common.Marshal(passkeyFinishRequest{FlowToken: result.Data.FlowToken, Credential: securityPasskeyResponse(t, key, result.Data.Options.PublicKey.Challenge, true, 0, verified)})
			require.NoError(t, err)
			response = securityEnrollmentRequest("POST", "/api/user/passkey/register/finish", string(body), "", identity, PasskeyRegisterFinish)
			var finished securityEnrollmentResponse
			require.NoError(t, common.Unmarshal(response.Body.Bytes(), &finished))
			assert.Equal(t, verified, finished.Success, response.Body.String())
			_, err = model.GetPasskeyByUserID(user.Id)
			if verified {
				require.NoError(t, err)
			} else {
				assert.ErrorIs(t, err, model.ErrPasskeyNotFound)
			}
		})
	}
}

func TestSecurityLoginRequiresConfiguredFactors(t *testing.T) {
	for _, test := range []struct {
		name             string
		twoFA, passkey   bool
		locked, disabled bool
		methods          []service.VerificationMethodOption
		unavailable      bool
	}{
		{name: "password without additional factors"},
		{name: "passkey requires verification", passkey: true, methods: []service.VerificationMethodOption{{Method: "passkey", Available: true}}},
		{name: "twofa requires verification", twoFA: true, methods: []service.VerificationMethodOption{{Method: "2fa", Available: true}}},
		{name: "both factors are alternatives", twoFA: true, passkey: true, methods: []service.VerificationMethodOption{{Method: "2fa", Available: true}, {Method: "passkey", Available: true}}},
		{name: "locked twofa permits passkey", twoFA: true, passkey: true, locked: true, methods: []service.VerificationMethodOption{{Method: "2fa", Available: false, Reason: service.ErrVerificationLocked.Error()}, {Method: "passkey", Available: true}}},
		{name: "disabled passkey permits twofa", twoFA: true, passkey: true, disabled: true, methods: []service.VerificationMethodOption{{Method: "2fa", Available: true}, {Method: "passkey", Available: false, Reason: "Passkey authentication is disabled."}}},
		{name: "only passkey disabled blocks password", passkey: true, disabled: true, unavailable: true},
		{name: "both factors unavailable block password", passkey: true, twoFA: true, disabled: true, locked: true, unavailable: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			user, _ := setupSecurityEnrollmentTest(t)
			previousPasswordLogin := common.PasswordLoginEnabled
			common.PasswordLoginEnabled = true
			t.Cleanup(func() { common.PasswordLoginEnabled = previousPasswordLogin })
			if test.passkey {
				require.NoError(t, model.DB.Create(&model.PasskeyCredential{UserID: user.Id, CredentialID: "login-key", PublicKey: "public-key"}).Error)
			}
			if test.twoFA {
				factor := &model.TwoFA{UserId: user.Id, Secret: "JBSWY3DPEHPK3PXP", IsEnabled: true}
				if test.locked {
					until := time.Now().Add(time.Minute)
					factor.LockedUntil = &until
				}
				require.NoError(t, model.DB.Create(factor).Error)
			}
			system_setting.GetPasskeySettings().Enabled = !test.disabled
			before, err := model.CountActiveUserSessions(user.Id, time.Now().Unix())
			require.NoError(t, err)
			response := securityEnrollmentRequest(http.MethodPost, "/api/user/login", `{"username":"enrollment-user","password":"enrollment-password"}`, "", service.AuthIdentity{}, Login)
			var result struct {
				Success bool `json:"success"`
				Data    struct {
					RequireVerification bool                               `json:"require_verification"`
					FlowToken           string                             `json:"flow_token"`
					ExpiresAt           int64                              `json:"expires_at"`
					AccessToken         string                             `json:"access_token"`
					Methods             []service.VerificationMethodOption `json:"methods"`
				} `json:"data"`
			}
			require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
			after, err := model.CountActiveUserSessions(user.Id, time.Now().Unix())
			require.NoError(t, err)
			if test.unavailable {
				assert.False(t, result.Success)
				assert.Equal(t, before, after)
				assert.Empty(t, response.Header().Values("Set-Cookie"))
				return
			}
			require.True(t, result.Success, response.Body.String())
			if len(test.methods) == 0 {
				assert.False(t, result.Data.RequireVerification)
				assert.NotEmpty(t, result.Data.AccessToken)
				assert.Equal(t, before+1, after)
				return
			}
			assert.True(t, result.Data.RequireVerification)
			assert.NotEmpty(t, result.Data.FlowToken)
			assert.Greater(t, result.Data.ExpiresAt, time.Now().Unix())
			assert.LessOrEqual(t, result.Data.ExpiresAt, time.Now().Add(5*time.Minute).Unix())
			assert.Equal(t, test.methods, result.Data.Methods)
			assert.Empty(t, result.Data.AccessToken)
			assert.Empty(t, response.Header().Values("Set-Cookie"))
			assert.Equal(t, before, after, "a pending challenge must not create a session")
		})
	}
}

type authFlowTestOAuthProvider struct {
	exchangeErr   error
	userInfoErr   error
	exchangeCalls int
	userInfoCalls int
}

func (*authFlowTestOAuthProvider) GetName() string { return "Auth Flow Test" }
func (*authFlowTestOAuthProvider) IsEnabled() bool { return true }
func (provider *authFlowTestOAuthProvider) ExchangeToken(context.Context, string, *gin.Context) (*oauth.OAuthToken, error) {
	provider.exchangeCalls++
	if provider.exchangeErr != nil {
		return nil, provider.exchangeErr
	}
	return &oauth.OAuthToken{}, nil
}
func (provider *authFlowTestOAuthProvider) GetUserInfo(context.Context, *oauth.OAuthToken) (*oauth.OAuthUser, error) {
	provider.userInfoCalls++
	if provider.userInfoErr != nil {
		return nil, provider.userInfoErr
	}
	return &oauth.OAuthUser{ProviderUserID: "external-user"}, nil
}
func (*authFlowTestOAuthProvider) IsUserIDTaken(string) bool                      { return false }
func (*authFlowTestOAuthProvider) FillUserByProviderID(*model.User, string) error { return nil }
func (*authFlowTestOAuthProvider) SetProviderUserID(*model.User, string)          {}
func (*authFlowTestOAuthProvider) GetProviderPrefix() string                      { return "flow_" }
func (*authFlowTestOAuthProvider) ProviderUserIDColumn() string                   { return "" }

func setupAuthFlowControllerTest(t *testing.T) *authFlowTestOAuthProvider {
	t.Helper()
	previousDB, previousLogDB := model.DB, model.LOG_DB
	previousRedis := common.RedisEnabled
	common.RedisEnabled = false
	previousType := common.MainDatabaseType()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.AuthFlow{}, &model.User{}, &model.UserSession{}, &model.AuditLog{}))
	model.DB, model.LOG_DB = db, db
	common.SetMainDatabaseType(common.DatabaseTypeSQLite)
	provider := &authFlowTestOAuthProvider{}
	oauth.Register("auth-flow-test", provider)
	t.Cleanup(func() {
		oauth.Unregister("auth-flow-test")
		model.DB, model.LOG_DB = previousDB, previousLogDB
		common.RedisEnabled = previousRedis
		common.SetMainDatabaseType(previousType)
	})
	return provider
}

func TestGenerateOAuthCodeCarriesAffiliateInLoginFlow(t *testing.T) {
	setupAuthFlowControllerTest(t)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/oauth/state", strings.NewReader(`{"provider":"auth-flow-test","intent":"login","aff":"invite-code"}`))
	c.Request.Header.Set("Content-Type", "application/json")

	GenerateOAuthCode(c)

	require.Equal(t, http.StatusOK, recorder.Code)
	var response struct {
		Success bool `json:"success"`
		Data    struct {
			FlowToken string `json:"flow_token"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
	require.True(t, response.Success)
	flow, err := model.GetAuthFlow(response.Data.FlowToken, model.AuthFlowMatch{
		Purpose: model.AuthFlowPurposeOAuth, Provider: "auth-flow-test", Intent: model.AuthFlowIntentLogin,
	})
	require.NoError(t, err)
	var payload oauthFlowPayload
	require.NoError(t, common.UnmarshalJsonStr(flow.Payload, &payload))
	assert.Equal(t, "invite-code", payload.AffiliateCode)
	assert.Zero(t, flow.UserId)
	assert.Empty(t, flow.SessionId)
}

func TestGenerateOAuthCodeBindsFlowToAuthenticatedSession(t *testing.T) {
	_, identity := setupSecurityEnrollmentTest(t)
	oauth.Register("auth-flow-test", &authFlowTestOAuthProvider{})
	t.Cleanup(func() { oauth.Unregister("auth-flow-test") })
	proof := issueSecurityEnrollmentProof(t, identity, service.VerificationOperation{Scope: service.VerificationScopeAccountBind, Context: []byte(`{"provider":"auth-flow-test"}`)}, service.VerificationMethodPassword)
	response := securityEnrollmentRequest(http.MethodPost, "/api/oauth/state", `{"provider":"auth-flow-test","intent":"bind"}`, proof, identity, GenerateOAuthCode)
	var result struct {
		Success bool `json:"success"`
		Data    struct {
			FlowToken string `json:"flow_token"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
	require.True(t, result.Success, response.Body.String())
	flow, err := model.GetAuthFlow(result.Data.FlowToken, model.AuthFlowMatch{Purpose: model.AuthFlowPurposeOAuth, Provider: "auth-flow-test", Intent: model.AuthFlowIntentBind, UserId: identity.UserID, SessionId: identity.SessionID})
	require.NoError(t, err)
	assert.Equal(t, identity.UserID, flow.UserId)
	assert.Equal(t, identity.SessionID, flow.SessionId)
}

func TestOAuthLoginConsumesFlowOnlyAfterProviderIdentity(t *testing.T) {
	provider := setupAuthFlowControllerTest(t)

	tests := []struct {
		name        string
		exchangeErr error
		userInfoErr error
	}{
		{name: "exchange failure", exchangeErr: errors.New("exchange failed")},
		{name: "user info failure", userInfoErr: errors.New("user info failed")},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			provider.exchangeErr = test.exchangeErr
			provider.userInfoErr = test.userInfoErr
			token, _, err := model.CreateAuthFlow(model.AuthFlowCreate{
				Purpose: model.AuthFlowPurposeOAuth, Provider: "auth-flow-test", Intent: model.AuthFlowIntentLogin,
				Payload: `{}`, ExpiresAt: time.Now().Add(time.Minute),
			})
			require.NoError(t, err)

			router := gin.New()
			router.GET("/api/oauth/:provider", HandleOAuth)
			request := httptest.NewRequest(http.MethodGet, "/api/oauth/auth-flow-test?state="+token+"&code=test", nil)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)

			flow, err := model.GetAuthFlow(token, model.AuthFlowMatch{
				Purpose: model.AuthFlowPurposeOAuth, Provider: "auth-flow-test", Intent: model.AuthFlowIntentLogin,
			})
			require.NoError(t, err)
			assert.Nil(t, flow.ConsumedAt)
		})
	}
}

func TestOAuthLoginConsumesFlowAfterProviderIdentityAndOnProviderError(t *testing.T) {
	provider := setupAuthFlowControllerTest(t)
	// The login fails after the flow is consumed: the provider identity is new
	// and registration is closed.
	previousRegister := common.RegisterEnabled
	common.RegisterEnabled = false
	t.Cleanup(func() { common.RegisterEnabled = previousRegister })

	provider.exchangeErr = nil
	provider.userInfoErr = nil
	successToken, _, err := model.CreateAuthFlow(model.AuthFlowCreate{
		Purpose: model.AuthFlowPurposeOAuth, Provider: "auth-flow-test", Intent: model.AuthFlowIntentLogin,
		Payload: `{}`, ExpiresAt: time.Now().Add(time.Minute),
	})
	require.NoError(t, err)
	router := gin.New()
	router.GET("/api/oauth/:provider", HandleOAuth)
	request := httptest.NewRequest(http.MethodGet, "/api/oauth/auth-flow-test?state="+successToken+"&code=test", nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	_, err = model.GetAuthFlow(successToken, model.AuthFlowMatch{Purpose: model.AuthFlowPurposeOAuth})
	assert.ErrorIs(t, err, model.ErrAuthFlowConsumed)
	assert.Equal(t, 1, provider.exchangeCalls)
	assert.Equal(t, 1, provider.userInfoCalls)

	providerErrorToken, _, err := model.CreateAuthFlow(model.AuthFlowCreate{
		Purpose: model.AuthFlowPurposeOAuth, Provider: "auth-flow-test", Intent: model.AuthFlowIntentLogin,
		Payload: `{}`, ExpiresAt: time.Now().Add(time.Minute),
	})
	require.NoError(t, err)
	request = httptest.NewRequest(http.MethodGet, "/api/oauth/auth-flow-test?state="+providerErrorToken+"&error=access_denied", nil)
	response = httptest.NewRecorder()
	router.ServeHTTP(response, request)
	_, err = model.GetAuthFlow(providerErrorToken, model.AuthFlowMatch{Purpose: model.AuthFlowPurposeOAuth})
	assert.ErrorIs(t, err, model.ErrAuthFlowConsumed)
	assert.Equal(t, 1, provider.exchangeCalls)
	assert.Equal(t, 1, provider.userInfoCalls)
}

func TestOAuthBindProviderErrorConsumesSessionBoundFlow(t *testing.T) {
	_, identity := setupSecurityEnrollmentTest(t)
	provider := &authFlowTestOAuthProvider{}
	oauth.Register("auth-flow-test", provider)
	t.Cleanup(func() { oauth.Unregister("auth-flow-test") })
	proof := issueSecurityEnrollmentProof(t, identity, service.VerificationOperation{Scope: service.VerificationScopeAccountBind, Context: []byte(`{"provider":"auth-flow-test"}`)}, service.VerificationMethodPassword)
	started := securityEnrollmentRequest(http.MethodPost, "/api/oauth/state", `{"provider":"auth-flow-test","intent":"bind"}`, proof, identity, GenerateOAuthCode)
	var result struct {
		Data struct {
			FlowToken string `json:"flow_token"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(started.Body.Bytes(), &result))
	require.NotEmpty(t, result.Data.FlowToken)
	response := securityEnrollmentRequest(http.MethodGet, "/api/oauth/auth-flow-test?state="+result.Data.FlowToken+"&error=access_denied&error_description=cancelled", "", "", identity, fromStartingBrowser(oauthBrowserBindingFrom(t, started), func(c *gin.Context) {
		c.Params = gin.Params{{Key: "provider", Value: "auth-flow-test"}}
		HandleOAuth(c)
	}))
	assert.Equal(t, http.StatusOK, response.Code)
	_, err := model.GetAuthFlow(result.Data.FlowToken, model.AuthFlowMatch{Purpose: model.AuthFlowPurposeOAuth})
	assert.ErrorIs(t, err, model.ErrAuthFlowConsumed)
	assert.Zero(t, provider.exchangeCalls)
	assert.Zero(t, provider.userInfoCalls)
}

// oauthBrowserBindingFrom returns the browser binding cookie that a
// POST /api/oauth/state response set.
func oauthBrowserBindingFrom(t *testing.T, started *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	var bindings []*http.Cookie
	for _, cookie := range started.Result().Cookies() {
		if cookie.Name == "new_api_oauth_binding" {
			bindings = append(bindings, cookie)
		}
	}
	require.Len(t, bindings, 1, "a flow start sets exactly one browser binding cookie")
	return bindings[0]
}

// fromStartingBrowser sends the binding cookie with the callback, as the
// browser that started the flow does.
func fromStartingBrowser(binding *http.Cookie, handler gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.AddCookie(&http.Cookie{Name: binding.Name, Value: binding.Value})
		handler(c)
	}
}

// newTestBindingNonce returns a well-formed binding nonce that no flow
// stores, such as another browser holds.
func newTestBindingNonce(t *testing.T) string {
	t.Helper()
	raw := make([]byte, 32)
	_, err := rand.Read(raw)
	require.NoError(t, err)
	return base64.RawURLEncoding.EncodeToString(raw)
}

// startOAuthLogin starts a login flow of the auth-flow-test provider from a
// browser that sends the binding cookie value (none when empty), and returns
// the response and the flow token.
func startOAuthLogin(t *testing.T, binding string) (*httptest.ResponseRecorder, string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/oauth/state", strings.NewReader(`{"provider":"auth-flow-test","intent":"login"}`))
	c.Request.Header.Set("Content-Type", "application/json")
	if binding != "" {
		c.Request.AddCookie(&http.Cookie{Name: "new_api_oauth_binding", Value: binding})
	}
	GenerateOAuthCode(c)
	require.Equal(t, http.StatusOK, recorder.Code)
	var response struct {
		Success bool `json:"success"`
		Data    struct {
			FlowToken string `json:"flow_token"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
	require.True(t, response.Success, recorder.Body.String())
	return recorder, response.Data.FlowToken
}

// storedBrowserBinding returns the browser binding the flow's payload holds.
func storedBrowserBinding(t *testing.T, flowToken string) (string, string) {
	t.Helper()
	flow, err := model.GetAuthFlow(flowToken, model.AuthFlowMatch{Purpose: model.AuthFlowPurposeOAuth})
	require.NoError(t, err)
	var payload map[string]any
	require.NoError(t, common.UnmarshalJsonStr(flow.Payload, &payload))
	binding, _ := payload["browser_binding"].(string)
	return binding, flow.Payload
}

func sha256Hex(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func TestGenerateOAuthCodeSetsBrowserBindingCookie(t *testing.T) {
	for _, secure := range []bool{false, true} {
		t.Run(fmt.Sprintf("SESSION_COOKIE_SECURE=%t", secure), func(t *testing.T) {
			setupAuthFlowControllerTest(t)
			previous := common.SessionCookieSecure
			common.SessionCookieSecure = secure
			t.Cleanup(func() { common.SessionCookieSecure = previous })

			started, flowToken := startOAuthLogin(t, "")
			binding := oauthBrowserBindingFrom(t, started)
			assert.Equal(t, "/api/oauth", binding.Path)
			assert.Empty(t, binding.Domain)
			assert.True(t, binding.HttpOnly)
			assert.Equal(t, http.SameSiteLaxMode, binding.SameSite)
			assert.Equal(t, secure, binding.Secure)
			assert.Equal(t, 600, binding.MaxAge)
			assert.WithinDuration(t, time.Now().Add(10*time.Minute), binding.Expires, time.Minute)
			require.Len(t, binding.Value, 43, "one nonce")
			raw, err := base64.RawURLEncoding.DecodeString(binding.Value)
			require.NoError(t, err)
			assert.Len(t, raw, 32)

			stored, payload := storedBrowserBinding(t, flowToken)
			assert.Equal(t, sha256Hex(binding.Value), stored)
			assert.NotContains(t, payload, binding.Value, "the flow stores only the hash")
		})
	}
}

func TestGenerateOAuthCodeKeepsRecentBrowserBindings(t *testing.T) {
	setupAuthFlowControllerTest(t)
	earlier := []string{newTestBindingNonce(t), newTestBindingNonce(t), newTestBindingNonce(t), newTestBindingNonce(t)}
	started, flowToken := startOAuthLogin(t, strings.Join(earlier, ".")+".not-a-nonce")

	values := strings.Split(oauthBrowserBindingFrom(t, started).Value, ".")
	require.Len(t, values, 4, "the fresh nonce and the three newest earlier ones")
	assert.Equal(t, earlier[:3], values[1:])
	assert.NotContains(t, earlier, values[0])
	stored, _ := storedBrowserBinding(t, flowToken)
	assert.Equal(t, sha256Hex(values[0]), stored, "the flow binds the fresh server nonce, never a supplied one")
}

// oauthTestNode is one node of a site: an engine that serves the flow start
// and the callback, signed in as identity when it names a user. Nodes share
// only the database.
func oauthTestNode(identity service.AuthIdentity) *gin.Engine {
	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		if identity.UserID == 0 {
			return
		}
		c.Set("id", identity.UserID)
		c.Set("role", common.RoleCommonUser)
		c.Set("session_id", identity.SessionID)
		c.Set("auth_version", identity.UserAuthVersion)
		c.Set("session_version", identity.SessionVersion)
	})
	engine.POST("/api/oauth/state", GenerateOAuthCode)
	engine.GET("/api/oauth/:provider", HandleOAuth)
	return engine
}

// A callback proceeds only from the browser that started the flow; the flow
// starts on one node and completes on another, which verifies it from the
// shared database alone. A refusal reaches no provider and keeps the flow.
func TestOAuthCallbackRequiresTheStartingBrowser(t *testing.T) {
	type testCase struct{ intent, browser string }
	var cases []testCase
	for _, intent := range []string{model.AuthFlowIntentLogin, model.AuthFlowIntentBind} {
		for _, browser := range []string{"starting browser", "no cookie", "another browser", "among recent bindings"} {
			cases = append(cases, testCase{intent, browser})
		}
	}
	cases = append(cases, testCase{model.AuthFlowIntentVerify, "no cookie"})
	for _, test := range cases {
		t.Run(test.intent+"/"+test.browser, func(t *testing.T) {
			user, identity := setupSecurityEnrollmentTest(t)
			const slug = "browser-binding-test"
			var provider *authFlowTestOAuthProvider
			request := map[string]string{"provider": slug, "intent": test.intent}
			proof := ""
			switch test.intent {
			case model.AuthFlowIntentLogin:
				login := &boundLoginOAuthProvider{userID: user.Id}
				provider = &login.authFlowTestOAuthProvider
				oauth.Register(slug, login)
				identity = service.AuthIdentity{}
			case model.AuthFlowIntentBind:
				github := &legacyGitHubOAuthProvider{providerUserID: "900001", legacyID: "octocat-legacy"}
				provider = &github.authFlowTestOAuthProvider
				oauth.Register(slug, github)
				proof = issueSecurityEnrollmentProof(t, identity, service.VerificationOperation{Scope: service.VerificationScopeAccountBind, Context: []byte(`{"provider":"` + slug + `"}`)}, service.VerificationMethodPassword)
			case model.AuthFlowIntentVerify:
				require.NoError(t, model.DB.Model(user).Updates(map[string]any{"password": "", "github_id": "linked-user", "email": "same@example.com"}).Error)
				verify := &enrollmentOAuthProvider{externalID: "linked-user"}
				provider = &verify.authFlowTestOAuthProvider
				oauth.Register(slug, verify)
				request["scope"] = "2fa.setup"
			}
			t.Cleanup(func() { oauth.Unregister(slug) })

			body, err := common.Marshal(request)
			require.NoError(t, err)
			startRequest := httptest.NewRequest(http.MethodPost, "/api/oauth/state", strings.NewReader(string(body)))
			startRequest.Header.Set("Content-Type", "application/json")
			startRequest.Header.Set("X-Security-Proof", proof)
			started := httptest.NewRecorder()
			oauthTestNode(identity).ServeHTTP(started, startRequest)
			var start struct {
				Success bool `json:"success"`
				Data    struct {
					FlowToken string `json:"flow_token"`
				} `json:"data"`
			}
			require.NoError(t, common.Unmarshal(started.Body.Bytes(), &start))
			require.True(t, start.Success, started.Body.String())
			binding := oauthBrowserBindingFrom(t, started)

			callback := httptest.NewRequest(http.MethodGet, "/api/oauth/"+slug+"?state="+start.Data.FlowToken+"&code=provider-code", nil)
			switch test.browser {
			case "starting browser":
				callback.AddCookie(&http.Cookie{Name: binding.Name, Value: binding.Value})
			case "another browser":
				callback.AddCookie(&http.Cookie{Name: binding.Name, Value: newTestBindingNonce(t)})
			case "among recent bindings":
				recent := []string{newTestBindingNonce(t), newTestBindingNonce(t), newTestBindingNonce(t), binding.Value}
				callback.AddCookie(&http.Cookie{Name: binding.Name, Value: strings.Join(recent, ".")})
			}
			response := httptest.NewRecorder()
			oauthTestNode(identity).ServeHTTP(response, callback)
			var result struct {
				Success    bool   `json:"success"`
				Code       string `json:"code"`
				MessageKey string `json:"message_key"`
			}
			require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))

			if test.browser == "no cookie" || test.browser == "another browser" {
				assert.Equal(t, http.StatusForbidden, response.Code)
				assert.False(t, result.Success)
				assert.Equal(t, "OAUTH_BROWSER_MISMATCH", result.Code)
				assert.Equal(t, "This authorization was not started in this browser. Please start again from this browser.", result.MessageKey)
				assert.Zero(t, provider.exchangeCalls)
				assert.Empty(t, response.Header().Values("Set-Cookie"))
				_, err := model.GetAuthFlow(start.Data.FlowToken, model.AuthFlowMatch{Purpose: model.AuthFlowPurposeOAuth})
				assert.NoError(t, err, "a refused callback leaves the flow to the starting browser")
				if test.intent == model.AuthFlowIntentBind {
					audits, params := legacyGitHubBindingAudits(t)
					require.Len(t, audits, 1)
					assert.False(t, audits[0].Success)
					var recorded map[string]any
					require.NoError(t, common.UnmarshalJsonStr(params[0], &recorded))
					assert.Equal(t, "OAUTH_BROWSER_MISMATCH", recorded["code"])
					assert.Equal(t, false, recorded["success"])
				}
				return
			}
			assert.Equal(t, 1, provider.exchangeCalls)
			assert.True(t, result.Success, response.Body.String())
			if test.intent == model.AuthFlowIntentBind {
				var bound model.User
				require.NoError(t, model.DB.First(&bound, user.Id).Error)
				assert.Equal(t, "900001", bound.GitHubId)
				return
			}
			assert.Contains(t, response.Body.String(), `"access_token"`, "the login returns a session bundle")
		})
	}
}

func TestOAuthProviderErrorFromAnotherBrowserLeavesFlowUnconsumed(t *testing.T) {
	provider := setupAuthFlowControllerTest(t)
	started, flowToken := startOAuthLogin(t, "")
	router := gin.New()
	router.GET("/api/oauth/:provider", HandleOAuth)
	path := "/api/oauth/auth-flow-test?state=" + flowToken + "&error=access_denied"
	match := model.AuthFlowMatch{Purpose: model.AuthFlowPurposeOAuth}

	foreign := httptest.NewRecorder()
	router.ServeHTTP(foreign, httptest.NewRequest(http.MethodGet, path, nil))
	assert.Equal(t, http.StatusForbidden, foreign.Code)
	assert.Contains(t, foreign.Body.String(), `"code":"OAUTH_BROWSER_MISMATCH"`)
	_, err := model.GetAuthFlow(flowToken, match)
	require.NoError(t, err, "another browser cannot burn the flow with a provider error")

	own := httptest.NewRequest(http.MethodGet, path, nil)
	own.AddCookie(oauthBrowserBindingFrom(t, started))
	response := httptest.NewRecorder()
	router.ServeHTTP(response, own)
	assert.Equal(t, http.StatusOK, response.Code)
	assert.Contains(t, response.Body.String(), `"success":false`)
	_, err = model.GetAuthFlow(flowToken, match)
	assert.ErrorIs(t, err, model.ErrAuthFlowConsumed)
	assert.Zero(t, provider.exchangeCalls)
}

// A flow written by a node without the browser check (rolling upgrade) has
// no binding, and its login completes without the cookie.
func TestOAuthCallbackAcceptsFlowsStartedByOlderNodes(t *testing.T) {
	user, _ := setupSecurityEnrollmentTest(t)
	const slug = "older-node-login-test"
	provider := &boundLoginOAuthProvider{userID: user.Id}
	oauth.Register(slug, provider)
	t.Cleanup(func() { oauth.Unregister(slug) })
	token, _, err := model.CreateAuthFlow(model.AuthFlowCreate{Purpose: model.AuthFlowPurposeOAuth, Provider: slug, Intent: model.AuthFlowIntentLogin, Payload: `{}`, ExpiresAt: time.Now().Add(time.Minute)})
	require.NoError(t, err)
	router := gin.New()
	router.GET("/api/oauth/:provider", HandleOAuth)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/oauth/"+slug+"?state="+token+"&code=provider-code", nil))
	assert.Equal(t, http.StatusOK, response.Code)
	assert.Contains(t, response.Body.String(), `"success":true`, response.Body.String())
	assert.Contains(t, response.Body.String(), `"access_token"`)
	assert.Equal(t, 1, provider.exchangeCalls)
}

func TestOAuthCallbackRejectsUnreadableFlowPayloadBeforeProvider(t *testing.T) {
	provider := setupAuthFlowControllerTest(t)
	token, _, err := model.CreateAuthFlow(model.AuthFlowCreate{
		Purpose: model.AuthFlowPurposeOAuth, Provider: "auth-flow-test", Intent: model.AuthFlowIntentLogin,
		Payload: `{invalid`, ExpiresAt: time.Now().Add(time.Minute),
	})
	require.NoError(t, err)
	router := gin.New()
	router.GET("/api/oauth/:provider", HandleOAuth)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/oauth/auth-flow-test?state="+token+"&code=test", nil))
	assert.Contains(t, response.Body.String(), `"code":"AUTH_FLOW_INVALID"`)
	assert.Zero(t, provider.exchangeCalls)
	_, err = model.GetAuthFlow(token, model.AuthFlowMatch{Purpose: model.AuthFlowPurposeOAuth})
	assert.NoError(t, err)
}

// legacyGitHubOAuthProvider follows the GitHub provider contract: the numeric
// account ID identifies the user, Extra["legacy_id"] carries the username and
// the verified email list is served on demand. Lookups go through the real
// github_id model queries.
type legacyGitHubOAuthProvider struct {
	authFlowTestOAuthProvider
	providerUserID     string
	legacyID           string
	verifiedEmails     []string
	verifiedEmailsErr  error
	verifiedEmailCalls int
}

func (*legacyGitHubOAuthProvider) GetName() string { return "GitHub" }
func (provider *legacyGitHubOAuthProvider) GetUserInfo(context.Context, *oauth.OAuthToken) (*oauth.OAuthUser, error) {
	return &oauth.OAuthUser{ProviderUserID: provider.providerUserID, Username: provider.legacyID, Extra: map[string]any{"legacy_id": provider.legacyID}}, nil
}
func (provider *legacyGitHubOAuthProvider) GetVerifiedEmails(context.Context, *oauth.OAuthToken) ([]string, error) {
	provider.verifiedEmailCalls++
	return provider.verifiedEmails, provider.verifiedEmailsErr
}
func (*legacyGitHubOAuthProvider) IsUserIDTaken(providerUserID string) bool {
	return model.IsGitHubIdAlreadyTaken(providerUserID)
}
func (*legacyGitHubOAuthProvider) FillUserByProviderID(user *model.User, providerUserID string) error {
	user.GitHubId = providerUserID
	return user.FillUserByGitHubId()
}
func (*legacyGitHubOAuthProvider) SetProviderUserID(user *model.User, providerUserID string) {
	user.GitHubId = providerUserID
}
func (*legacyGitHubOAuthProvider) GetProviderPrefix() string    { return "github_" }
func (*legacyGitHubOAuthProvider) ProviderUserIDColumn() string { return "github_id" }

// legacyGitHubOAuthLogin registers provider for one test and completes an OAuth
// login callback with it.
func legacyGitHubOAuthLogin(t *testing.T, provider *legacyGitHubOAuthProvider) *httptest.ResponseRecorder {
	t.Helper()
	const slug = "github-legacy-login-test"
	oauth.Register(slug, provider)
	t.Cleanup(func() { oauth.Unregister(slug) })
	token, _, err := model.CreateAuthFlow(model.AuthFlowCreate{Purpose: model.AuthFlowPurposeOAuth, Provider: slug, Intent: model.AuthFlowIntentLogin, Payload: `{}`, ExpiresAt: time.Now().Add(time.Minute)})
	require.NoError(t, err)
	router := gin.New()
	router.GET("/api/oauth/:provider", HandleOAuth)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/oauth/"+slug+"?state="+token+"&code=provider-code", nil))
	return response
}

// legacyGitHubBindingAudits returns the account binding audit rows in creation
// order together with their encoded parameters.
func legacyGitHubBindingAudits(t *testing.T) ([]model.AuditLog, []string) {
	t.Helper()
	var audits []model.AuditLog
	require.NoError(t, model.LOG_DB.Where("action = ?", "user.binding_bind").Order("id").Find(&audits).Error)
	params := make([]string, 0, len(audits))
	for _, audit := range audits {
		require.NotNil(t, audit.Other.Op)
		encoded, err := common.Marshal(audit.Other.Op.Params)
		require.NoError(t, err)
		params = append(params, string(encoded))
	}
	return audits, params
}

func TestOAuthLoginLegacyGitHubBindingRequiresAccountEvidence(t *testing.T) {
	const declined = "This GitHub account cannot be linked to an existing account automatically, please sign in or register another way and then link GitHub in account settings"
	tests := []struct {
		name              string
		existingGitHubID  string
		existingDeleted   bool
		withoutEmail      bool
		legacyID          string
		verifiedEmails    []string
		verifiedEmailsErr error
		registerEnabled   bool
		expectLogin       bool
		expectMigration   bool
		expectNewAccount  bool
		expectEmailCalls  int
		expectAuditParams string
	}{
		{name: "numeric legacy value registers a new account", existingGitHubID: "424242", legacyID: "424242", verifiedEmails: []string{"legacy-github@example.com"}, registerEnabled: true, expectLogin: true, expectNewAccount: true},
		{name: "numeric legacy value with registration disabled", existingGitHubID: "424242", legacyID: "424242", verifiedEmails: []string{"legacy-github@example.com"}},
		{name: "soft-deleted legacy row registers a new account", existingGitHubID: "octocat-legacy", existingDeleted: true, legacyID: "octocat-legacy", verifiedEmails: []string{"legacy-github@example.com"}, registerEnabled: true, expectLogin: true, expectNewAccount: true},
		{
			name: "verified email match migrates", existingGitHubID: "octocat-legacy", legacyID: "octocat-legacy",
			verifiedEmails: []string{"other@example.com", " Legacy-GitHub@Example.com "}, expectLogin: true, expectMigration: true, expectEmailCalls: 1,
			// No SMTP server is configured in tests, so the notification attempt is recorded as failed.
			expectAuditParams: `{"provider":"github","legacy_migration":true,"legacy_id":"octocat-legacy","provider_user_id":"900001","verified_email_matched":true,"success":true,"notification_failed":true}`,
		},
		{
			name: "no matching verified email declines", existingGitHubID: "octocat-legacy", legacyID: "octocat-legacy",
			verifiedEmails: []string{"other@example.com"}, registerEnabled: true, expectEmailCalls: 1,
			expectAuditParams: `{"provider":"github","legacy_migration":true,"legacy_id":"octocat-legacy","provider_user_id":"900001","success":false,"reason":"no_matching_evidence"}`,
		},
		{
			name: "verified emails failure declines", existingGitHubID: "octocat-legacy", legacyID: "octocat-legacy",
			verifiedEmailsErr: errors.New("emails unavailable"), registerEnabled: true, expectEmailCalls: 1,
			expectAuditParams: `{"provider":"github","legacy_migration":true,"legacy_id":"octocat-legacy","provider_user_id":"900001","success":false,"reason":"verified_emails_unavailable"}`,
		},
		{
			name: "account without email declines before asking the provider", existingGitHubID: "octocat-legacy", withoutEmail: true, legacyID: "octocat-legacy",
			verifiedEmails: []string{"legacy-github@example.com"}, registerEnabled: true,
			expectAuditParams: `{"provider":"github","legacy_migration":true,"legacy_id":"octocat-legacy","provider_user_id":"900001","success":false,"reason":"no_matching_evidence"}`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			setupSecurityEnrollmentTest(t)
			previousRegister := common.RegisterEnabled
			common.RegisterEnabled = test.registerEnabled
			t.Cleanup(func() { common.RegisterEnabled = previousRegister })
			existing := &model.User{Username: "legacy-github", Email: "legacy-github@example.com", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AffCode: "legacy-github", AuthVersion: 1, GitHubId: test.existingGitHubID}
			if test.withoutEmail {
				existing.Email = ""
			}
			require.NoError(t, model.DB.Create(existing).Error)
			if test.existingDeleted {
				require.NoError(t, model.DB.Delete(existing).Error)
			}
			provider := &legacyGitHubOAuthProvider{providerUserID: "900001", legacyID: test.legacyID, verifiedEmails: test.verifiedEmails, verifiedEmailsErr: test.verifiedEmailsErr}
			response := legacyGitHubOAuthLogin(t, provider)
			var result struct {
				Success bool   `json:"success"`
				Message string `json:"message"`
				Data    struct {
					User struct {
						Id int `json:"id"`
					} `json:"user"`
				} `json:"data"`
			}
			require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
			require.Equal(t, test.expectLogin, result.Success, response.Body.String())
			assert.Equal(t, test.expectEmailCalls, provider.verifiedEmailCalls)

			var reloaded model.User
			require.NoError(t, model.DB.Unscoped().First(&reloaded, existing.Id).Error)
			audits, params := legacyGitHubBindingAudits(t)
			if test.expectAuditParams == "" {
				assert.Empty(t, audits)
			} else {
				require.Len(t, audits, 1)
				assert.Equal(t, existing.Id, audits[0].UserId)
				assert.Equal(t, common.RoleCommonUser, audits[0].ActorRole)
				assert.Equal(t, test.expectMigration, audits[0].Success)
				assert.JSONEq(t, test.expectAuditParams, params[0])
			}
			if test.expectMigration {
				assert.Equal(t, existing.Id, result.Data.User.Id)
				assert.Equal(t, "900001", reloaded.GitHubId)
				assert.NotEmpty(t, response.Header().Values("Set-Cookie"))
				return
			}
			assert.Equal(t, test.existingGitHubID, reloaded.GitHubId, "the existing binding must stay untouched")
			if test.expectNewAccount {
				var created model.User
				require.NoError(t, model.DB.Where("github_id = ?", "900001").First(&created).Error)
				assert.NotEqual(t, existing.Id, created.Id)
				assert.Equal(t, created.Id, result.Data.User.Id)
				return
			}
			assert.Empty(t, response.Header().Values("Set-Cookie"))
			if test.expectAuditParams != "" {
				assert.Equal(t, declined, result.Message)
			}
		})
	}
}

func TestOAuthLoginLegacyGitHubBindingMigratesAfterLoginVerification(t *testing.T) {
	for _, interference := range []string{"none", "pending id claimed by another account", "binding relinked meanwhile"} {
		t.Run(interference, func(t *testing.T) {
			setupSecurityEnrollmentTest(t)
			existing := &model.User{Username: "legacy-github", Email: "legacy-github@example.com", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AffCode: "legacy-github", AuthVersion: 1, GitHubId: "octocat-legacy"}
			require.NoError(t, model.DB.Create(existing).Error)
			factor := &model.TwoFA{UserId: existing.Id, Secret: "JBSWY3DPEHPK3PXP", IsEnabled: true}
			require.NoError(t, model.DB.Create(factor).Error)
			provider := &legacyGitHubOAuthProvider{providerUserID: "900001", legacyID: "octocat-legacy", verifiedEmails: []string{"legacy-github@example.com"}}
			response := legacyGitHubOAuthLogin(t, provider)
			var challenge struct {
				Success bool                   `json:"success"`
				Data    service.LoginChallenge `json:"data"`
			}
			require.NoError(t, common.Unmarshal(response.Body.Bytes(), &challenge))
			require.True(t, challenge.Success, response.Body.String())
			require.True(t, challenge.Data.RequireVerification)
			assert.Equal(t, []service.VerificationMethodOption{{Method: "2fa", Available: true}}, challenge.Data.Methods)
			assert.Empty(t, response.Header().Values("Set-Cookie"))
			assert.Zero(t, provider.verifiedEmailCalls, "a second factor is checked before the provider emails")
			var reloaded model.User
			require.NoError(t, model.DB.First(&reloaded, existing.Id).Error)
			assert.Equal(t, "octocat-legacy", reloaded.GitHubId, "the binding waits for the verification")
			audits, _ := legacyGitHubBindingAudits(t)
			assert.Empty(t, audits)

			expectedGitHubID, expectLogin := "900001", true
			switch interference {
			case "pending id claimed by another account":
				other := &model.User{Username: "other-github", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AffCode: "other-github", AuthVersion: 1, GitHubId: "900001"}
				require.NoError(t, model.DB.Create(other).Error)
				expectedGitHubID, expectLogin = "octocat-legacy", false
			case "binding relinked meanwhile":
				require.NoError(t, model.DB.Model(existing).Update("github_id", "relinked-legacy").Error)
				expectedGitHubID = "relinked-legacy"
			}
			code, err := totp.GenerateCode(factor.Secret, time.Now())
			require.NoError(t, err)
			body, err := common.Marshal(map[string]string{"flow_token": challenge.Data.FlowToken, "code": code})
			require.NoError(t, err)
			for attempt := range 2 {
				response = securityEnrollmentRequest(http.MethodPost, "/api/user/login/verify", string(body), "", service.AuthIdentity{}, VerifyLogin)
				var result securityEnrollmentResponse
				require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
				assert.Equal(t, attempt == 0 && expectLogin, result.Success, response.Body.String())
				if attempt == 0 && !expectLogin {
					assert.Equal(t, "ACCOUNT_ALREADY_BOUND", result.Code)
				}
				if result.Success {
					assert.NotEmpty(t, response.Header().Values("Set-Cookie"))
				} else {
					assert.Empty(t, response.Header().Values("Set-Cookie"))
				}
			}
			require.NoError(t, model.DB.First(&reloaded, existing.Id).Error)
			assert.Equal(t, expectedGitHubID, reloaded.GitHubId)
			sessions, err := model.CountActiveUserSessions(existing.Id, time.Now().Unix())
			require.NoError(t, err)
			expectedSessions := 0
			if expectLogin {
				expectedSessions = 1
			}
			assert.EqualValues(t, expectedSessions, sessions, "the consumed challenge cannot be replayed")
			audits, params := legacyGitHubBindingAudits(t)
			if interference != "none" {
				assert.Empty(t, audits)
				return
			}
			require.Len(t, audits, 1)
			assert.Equal(t, existing.Id, audits[0].UserId)
			assert.Equal(t, common.RoleCommonUser, audits[0].ActorRole)
			assert.True(t, audits[0].Success)
			// No SMTP server is configured in tests, so the notification attempt is recorded as failed.
			assert.JSONEq(t, `{"provider":"github","legacy_migration":true,"legacy_id":"octocat-legacy","provider_user_id":"900001","verification_method":"2fa","success":true,"notification_failed":true}`, params[0])
		})
	}
}

func TestOAuthBindIgnoresLegacyGitHubUsernames(t *testing.T) {
	tests := []struct {
		name          string
		ownGitHubID   string
		otherGitHubID string
		legacyID      string
		expectBound   bool
	}{
		{name: "another account's legacy username does not block binding", otherGitHubID: "octocat-legacy", legacyID: "octocat-legacy", expectBound: true},
		{name: "own legacy username is replaced", ownGitHubID: "octocat-legacy", otherGitHubID: "unrelated-legacy", legacyID: "octocat-legacy", expectBound: true},
		{name: "numeric legacy value does not collide", otherGitHubID: "424242", legacyID: "424242", expectBound: true},
		{name: "numeric ID held by another account is rejected", otherGitHubID: "900001", legacyID: "octocat-legacy"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			user, identity := setupSecurityEnrollmentTest(t)
			if test.ownGitHubID != "" {
				require.NoError(t, model.DB.Model(user).Update("github_id", test.ownGitHubID).Error)
			}
			other := &model.User{Username: "other-github", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AffCode: "other-github", AuthVersion: 1, GitHubId: test.otherGitHubID}
			require.NoError(t, model.DB.Create(other).Error)
			const slug = "github-legacy-bind-test"
			oauth.Register(slug, &legacyGitHubOAuthProvider{providerUserID: "900001", legacyID: test.legacyID})
			t.Cleanup(func() { oauth.Unregister(slug) })
			proof := issueSecurityEnrollmentProof(t, identity, service.VerificationOperation{Scope: service.VerificationScopeAccountBind, Context: []byte(`{"provider":"` + slug + `"}`)}, service.VerificationMethodPassword)
			started := securityEnrollmentRequest(http.MethodPost, "/api/oauth/state", `{"provider":"`+slug+`","intent":"bind"}`, proof, identity, GenerateOAuthCode)
			var flow struct {
				Data struct {
					FlowToken string `json:"flow_token"`
				} `json:"data"`
			}
			require.NoError(t, common.Unmarshal(started.Body.Bytes(), &flow))
			require.NotEmpty(t, flow.Data.FlowToken, started.Body.String())
			response := securityEnrollmentRequest(http.MethodGet, "/api/oauth/"+slug+"?state="+flow.Data.FlowToken+"&code=provider-code", "", "", identity, fromStartingBrowser(oauthBrowserBindingFrom(t, started), func(c *gin.Context) {
				c.Params = gin.Params{{Key: "provider", Value: slug}}
				HandleOAuth(c)
			}))
			var result struct {
				Success bool   `json:"success"`
				Message string `json:"message"`
			}
			require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
			assert.Equal(t, test.expectBound, result.Success, response.Body.String())

			var bound, untouched model.User
			require.NoError(t, model.DB.First(&bound, user.Id).Error)
			require.NoError(t, model.DB.First(&untouched, other.Id).Error)
			assert.Equal(t, test.otherGitHubID, untouched.GitHubId)
			if test.expectBound {
				assert.Equal(t, "900001", bound.GitHubId)
				return
			}
			assert.Equal(t, test.ownGitHubID, bound.GitHubId)
			assert.Equal(t, "This GitHub account has already been bound", result.Message)
		})
	}
}

func TestOAuthRegistrationPersistsInviter(t *testing.T) {
	db, dialect := openTaskDialectDatabase(t, &model.User{}, &model.Log{})
	oldDB, oldLogDB := model.DB, model.LOG_DB
	oldMain, oldLog := common.MainDatabaseType(), common.LogDatabaseType()
	oldRedis, oldRegister, oldRegisterLimit := common.RedisEnabled, common.RegisterEnabled, common.RegisterIPRateLimitEnabled
	oldNew, oldInvitee, oldInviter := common.QuotaForNewUser, common.QuotaForInvitee, common.QuotaForInviter
	model.DB, model.LOG_DB = db, db
	common.SetDatabaseTypes(dialect, dialect)
	common.RedisEnabled, common.RegisterEnabled, common.RegisterIPRateLimitEnabled = false, true, false
	common.QuotaForNewUser, common.QuotaForInvitee, common.QuotaForInviter = 0, 0, 0
	t.Cleanup(func() {
		model.DB, model.LOG_DB = oldDB, oldLogDB
		common.SetDatabaseTypes(oldMain, oldLog)
		common.RedisEnabled, common.RegisterEnabled, common.RegisterIPRateLimitEnabled = oldRedis, oldRegister, oldRegisterLimit
		common.QuotaForNewUser, common.QuotaForInvitee, common.QuotaForInviter = oldNew, oldInvitee, oldInviter
	})
	inviter := model.User{Username: "inviter", AffCode: "valid-aff", Status: common.UserStatusEnabled}
	require.NoError(t, db.Create(&inviter).Error)
	for _, tc := range []struct {
		name, code string
		want       int
	}{
		{"valid", "valid-aff", inviter.Id}, {"missing", "", 0}, {"invalid", "unknown-aff", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx.Request = httptest.NewRequest(http.MethodGet, "/api/oauth/github", nil)
			provider := &oauth.GitHubProvider{}
			identity := &oauth.OAuthUser{ProviderUserID: "inviter-test-" + tc.name, Username: "oauth-" + tc.name}
			created, _, err := findOrCreateOAuthUser(ctx, provider, identity, &oauth.OAuthToken{}, tc.code)
			require.NoError(t, err)
			var stored model.User
			require.NoError(t, db.First(&stored, created.Id).Error)
			assert.Equal(t, tc.want, stored.InviterId)
			assert.Equal(t, identity.ProviderUserID, stored.GitHubId)
			existing, _, err := findOrCreateOAuthUser(ctx, provider, identity, &oauth.OAuthToken{}, "valid-aff")
			require.NoError(t, err)
			assert.Equal(t, created.Id, existing.Id)
			require.NoError(t, db.First(&stored, created.Id).Error)
			assert.Equal(t, tc.want, stored.InviterId, "login must not reassign the inviter")
		})
	}
}

// setupOAuthSignUpTest opens the database TEST_MANAGE_USER_DIALECT selects and
// applies the email policy of the reported incident: qq.com addresses only,
// by QQ number, without aliases.
func setupOAuthSignUpTest(t *testing.T) *gorm.DB {
	t.Helper()
	db := setupManageUserTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.UserOAuthBinding{}))
	previousRegister, previousQQ := common.RegisterEnabled, common.EmailQQNumericOnlyEnabled
	previousDomain, previousWhitelist, previousAlias := common.EmailDomainRestrictionEnabled, common.EmailDomainWhitelist, common.EmailAliasRestrictionEnabled
	previousLimit, previousNum, previousMinutes := common.RegisterIPRateLimitEnabled, common.RegisterIPRateLimitNum, common.RegisterIPRateLimitMinutes
	common.RegisterEnabled, common.EmailQQNumericOnlyEnabled = true, true
	common.EmailDomainRestrictionEnabled, common.EmailDomainWhitelist, common.EmailAliasRestrictionEnabled = true, []string{"qq.com"}, true
	common.RegisterIPRateLimitEnabled = false
	t.Cleanup(func() {
		common.RegisterEnabled, common.EmailQQNumericOnlyEnabled = previousRegister, previousQQ
		common.EmailDomainRestrictionEnabled, common.EmailDomainWhitelist, common.EmailAliasRestrictionEnabled = previousDomain, previousWhitelist, previousAlias
		common.RegisterIPRateLimitEnabled, common.RegisterIPRateLimitNum, common.RegisterIPRateLimitMinutes = previousLimit, previousNum, previousMinutes
	})
	return db
}

// oauthSignUpContext is the request context of an OAuth callback from remoteAddr.
func oauthSignUpContext(remoteAddr string) *gin.Context {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/api/oauth/test", nil)
	c.Request.RemoteAddr = remoteAddr
	return c
}

func TestOAuthSignUpStoresOnlyVerifiedEmailsThatMeetThePolicy(t *testing.T) {
	db := setupOAuthSignUpTest(t)
	// example.com is allowed too: unlike QQ numbers, its addresses have
	// letters with Unicode case variants.
	common.EmailDomainWhitelist = []string{"qq.com", "example.com"}
	var userInfoMutex sync.Mutex
	userInfo := ""
	setUserInfo := func(body string) {
		userInfoMutex.Lock()
		defer userInfoMutex.Unlock()
		userInfo = body
	}
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer provider-token", r.Header.Get("Authorization"))
		userInfoMutex.Lock()
		defer userInfoMutex.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(userInfo))
	}))
	t.Cleanup(idp.Close)
	oidcSettings := system_setting.GetOIDCSettings()
	previousEndpoint := oidcSettings.UserInfoEndpoint
	oidcSettings.UserInfoEndpoint = idp.URL
	t.Cleanup(func() { oidcSettings.UserInfoEndpoint = previousEndpoint })
	custom := oauth.NewGenericOAuthProvider(&model.CustomOAuthProvider{
		Id: 77, Slug: "email-trust", Name: "Email trust", Enabled: true,
		UserIdField: "sub", EmailField: "email", UserInfoEndpoint: idp.URL,
	})
	// The root email_verified claim speaks for the root email claim only, not
	// for an address mapped from another field.
	customNested := oauth.NewGenericOAuthProvider(&model.CustomOAuthProvider{
		Id: 78, Slug: "nested-email", Name: "Nested email", Enabled: true,
		UserIdField: "sub", EmailField: "profile.contact_email", UserInfoEndpoint: idp.URL,
	})
	customMail := oauth.NewGenericOAuthProvider(&model.CustomOAuthProvider{
		Id: 79, Slug: "mail-field", Name: "Mail field", Enabled: true,
		UserIdField: "sub", EmailField: "mail", UserInfoEndpoint: idp.URL,
	})
	oidc := &oauth.OIDCProvider{}
	providerToken := &oauth.OAuthToken{AccessToken: "provider-token", TokenType: "Bearer"}

	for _, tc := range []struct {
		name      string
		provider  oauth.Provider
		userInfo  string
		wantEmail string
	}{
		{"oidc unverified", oidc, `{"sub":"oidc-1","email":"10001@qq.com","email_verified":false}`, ""},
		{"oidc without the claim", oidc, `{"sub":"oidc-2","email":"10002@qq.com"}`, ""},
		{"oidc claim that is not true", oidc, `{"sub":"oidc-3","email":"10003@qq.com","email_verified":1}`, ""},
		{"oidc verified", oidc, `{"sub":"oidc-4","email":" 10004@QQ.com ","email_verified":true}`, "10004@qq.com"},
		{"oidc verified as a string", oidc, `{"sub":"oidc-5","email":"10005@qq.com","email_verified":"TRUE"}`, "10005@qq.com"},
		{"oidc verified outside the whitelist", oidc, `{"sub":"oidc-6","email":"someone@gmail.com","email_verified":true}`, ""},
		{"oidc verified QQ alias", oidc, `{"sub":"oidc-7","email":"owner.name@qq.com","email_verified":true}`, ""},
		{"custom verified", custom, `{"sub":"custom-1","email":"10006@qq.com","email_verified":true}`, "10006@qq.com"},
		{"custom unverified", custom, `{"sub":"custom-2","email":"10007@qq.com","email_verified":"false"}`, ""},
		{"custom without the claim", custom, `{"sub":"custom-3","email":"10008@qq.com"}`, ""},
		{"custom claim below the root", custom, `{"sub":"custom-4","email":"10009@qq.com","profile":{"email_verified":true}}`, ""},
		{"custom verified QQ alias", custom, `{"sub":"custom-5","email":"owner@qq.com","email_verified":true}`, ""},
		{"custom nested field that is not the root email", customNested, `{"sub":"nested-1","email":"10012@qq.com","email_verified":true,"profile":{"contact_email":"10013@qq.com"}}`, ""},
		{"custom nested field that is the root email", customNested, `{"sub":"nested-2","email":"10014@qq.com","email_verified":true,"profile":{"contact_email":" 10014@QQ.com "}}`, "10014@qq.com"},
		{"custom mail field that is not the root email", customMail, `{"sub":"mail-1","email":"10015@qq.com","email_verified":true,"mail":"10016@qq.com"}`, ""},
		{"custom mail field without a root email", customMail, `{"sub":"mail-2","email_verified":true,"mail":"10017@qq.com"}`, ""},
		{"custom mail field that is the root email", customMail, `{"sub":"mail-3","email":"10018@qq.com","email_verified":true,"mail":"10018@qq.com"}`, "10018@qq.com"},
		{"custom mail field that is the root email in another case", customMail, `{"sub":"mail-4","email":"Sales@Example.com","email_verified":true,"mail":"sales@example.com"}`, "sales@example.com"},
		// Unicode case folding matches ſ and the Kelvin sign with s and k, and
		// strings.ToLower turns the Kelvin sign and U+0130 into k and i: the
		// provider verified none of the ASCII addresses that would come out.
		{"custom mail field that a long s in the root email folds into", customMail, `{"sub":"mail-5","email":"\u017Fales@example.com","email_verified":true,"mail":"sales@example.com"}`, ""},
		{"custom mail field that a Kelvin sign in the root email folds into", customMail, `{"sub":"mail-6","email":"\u212Arystal@example.com","email_verified":true,"mail":"krystal@example.com"}`, ""},
		{"custom verified with a Kelvin sign", custom, `{"sub":"custom-6","email":"\u212Aate@example.com","email_verified":true}`, ""},
		{"oidc verified with a dotted capital I", oidc, `{"sub":"oidc-8","email":"\u0130nfo@example.com","email_verified":true}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setUserInfo(tc.userInfo)
			identity, err := tc.provider.GetUserInfo(context.Background(), providerToken)
			require.NoError(t, err)
			created, _, err := findOrCreateOAuthUser(oauthSignUpContext("203.0.113.8:4321"), tc.provider, identity, providerToken, "")
			require.NoError(t, err, "an unusable provider email never blocks the sign-up")
			var stored model.User
			require.NoError(t, db.First(&stored, created.Id).Error)
			assert.Equal(t, tc.wantEmail, stored.Email)
			assert.Equal(t, common.UserStatusEnabled, stored.Status)
		})
	}

	// A verified address another account holds still refuses the sign-up.
	require.NoError(t, db.Create(&model.User{Username: "email-owner", Password: "owner-password", Email: "10010@qq.com", AffCode: "email-owner"}).Error)
	setUserInfo(`{"sub":"oidc-taken","email":"10010@qq.com","email_verified":true}`)
	identity, err := oidc.GetUserInfo(context.Background(), providerToken)
	require.NoError(t, err)
	_, _, err = findOrCreateOAuthUser(oauthSignUpContext("203.0.113.8:4321"), oidc, identity, providerToken, "")
	assert.IsType(t, &OAuthEmailAlreadyTakenError{}, err)
	var count int64
	require.NoError(t, db.Model(&model.User{}).Where("oidc_id = ?", "oidc-taken").Count(&count).Error)
	assert.Zero(t, count)

	// A deleted account keeps its OIDC subject: signing in with it again is
	// answered like for GitHub, without signing up a second account, also
	// when the provider email is not stored and so cannot collide with the
	// deleted account (an unverified one, a verified one outside the policy).
	// Each case signs up its own subject, so it does not depend on the cases
	// above.
	for _, tc := range []struct{ name, userInfo string }{
		{"deleted account with an unverified email", `{"sub":"oidc-deleted-unverified","email":"10021@qq.com","email_verified":false}`},
		{"deleted account with an email outside the policy", `{"sub":"oidc-deleted-outside-policy","email":"deleted@gmail.com","email_verified":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setUserInfo(tc.userInfo)
			identity, err := oidc.GetUserInfo(context.Background(), providerToken)
			require.NoError(t, err)
			account, _, err := findOrCreateOAuthUser(oauthSignUpContext("203.0.113.8:4321"), oidc, identity, providerToken, "")
			require.NoError(t, err)
			require.Empty(t, account.Email)
			require.NoError(t, db.Delete(account).Error)

			recorder := httptest.NewRecorder()
			login, _ := gin.CreateTestContext(recorder)
			login.Request = httptest.NewRequest(http.MethodGet, "/api/oauth/oidc", nil)
			login.Request.RemoteAddr = "203.0.113.8:4321"
			handleOAuthLogin(login, oidc, identity, providerToken, &model.AuthFlow{Payload: `{}`})
			assert.JSONEq(t, `{"success":false,"message":"User has been deleted","message_key":"User has been deleted"}`, recorder.Body.String())
			var count int64
			require.NoError(t, db.Unscoped().Model(&model.User{}).Where("oidc_id = ?", identity.ProviderUserID).Count(&count).Error)
			assert.EqualValues(t, 1, count, "no second account")
		})
	}
	t.Run("live account", func(t *testing.T) {
		setUserInfo(`{"sub":"oidc-live","email":"10022@qq.com","email_verified":true}`)
		identity, err := oidc.GetUserInfo(context.Background(), providerToken)
		require.NoError(t, err)
		created, _, err := findOrCreateOAuthUser(oauthSignUpContext("203.0.113.8:4321"), oidc, identity, providerToken, "")
		require.NoError(t, err)
		existing, _, err := findOrCreateOAuthUser(oauthSignUpContext("203.0.113.8:4321"), oidc, identity, providerToken, "")
		require.NoError(t, err, "a live OIDC account still signs in")
		assert.Equal(t, created.Id, existing.Id)
		assert.Equal(t, "10022@qq.com", existing.Email)
		var count int64
		require.NoError(t, db.Unscoped().Model(&model.User{}).Where("oidc_id = ?", "oidc-live").Count(&count).Error)
		assert.EqualValues(t, 1, count)
	})
}

// GitHub's user endpoint returns only the public profile email, and GitHub
// accepts only a verified address as that: a sign-up stores it, and an
// account without a public email signs up without one.
func TestGitHubSignUpStoresThePublicProfileEmail(t *testing.T) {
	db := setupOAuthSignUpTest(t)
	userInfo := ""
	originalTransport := http.DefaultTransport
	http.DefaultTransport = emailHTTPTransport(func(request *http.Request) (*http.Response, error) {
		assert.Equal(t, "https://api.github.com/user", request.URL.String())
		assert.Equal(t, "Bearer github-token", request.Header.Get("Authorization"))
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(userInfo))}, nil
	})
	t.Cleanup(func() { http.DefaultTransport = originalTransport })
	github := &oauth.GitHubProvider{}
	token := &oauth.OAuthToken{AccessToken: "github-token"}

	for _, tc := range []struct {
		name, userInfo, email string
		verified              bool
	}{
		{"public email", `{"id":7001,"login":"octo-public","name":"Octo","email":"10019@qq.com"}`, "10019@qq.com", true},
		{"no public email", `{"id":7002,"login":"octo-private","name":"Octo","email":null}`, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			userInfo = tc.userInfo
			identity, err := github.GetUserInfo(context.Background(), token)
			require.NoError(t, err)
			assert.Equal(t, tc.email, identity.Email)
			assert.Equal(t, tc.verified, identity.EmailVerified)
			created, _, err := findOrCreateOAuthUser(oauthSignUpContext("203.0.113.8:4321"), github, identity, token, "")
			require.NoError(t, err)
			var stored model.User
			require.NoError(t, db.First(&stored, created.Id).Error)
			assert.Equal(t, tc.email, stored.Email)
			assert.Equal(t, identity.ProviderUserID, stored.GitHubId)
		})
	}
}

// A WeChat sign-up through its route is audited as a registration, with the
// wechat method, the client address and the user agent.
func TestWeChatSignUpIsAuditedAsARegistration(t *testing.T) {
	db := setupOAuthSignUpTest(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "wechat-code", r.URL.Query().Get("code"))
		_, _ = w.Write([]byte(`{"success":true,"data":"audit-wechat"}`))
	}))
	t.Cleanup(upstream.Close)
	previousWeChat, previousAddress := common.WeChatAuthEnabled, common.WeChatServerAddress
	common.WeChatAuthEnabled, common.WeChatServerAddress = true, upstream.URL
	t.Cleanup(func() { common.WeChatAuthEnabled, common.WeChatServerAddress = previousWeChat, previousAddress })
	router := gin.New()
	router.GET("/api/oauth/wechat", WeChatAuth)

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/oauth/wechat?code=wechat-code", nil)
	request.RemoteAddr = "203.0.113.7:4321"
	request.Header.Set("User-Agent", "register-test-agent")
	router.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Contains(t, recorder.Body.String(), `"success":true`)
	var created model.User
	require.NoError(t, db.Where("wechat_id = ?", "audit-wechat").First(&created).Error)
	assertRegisterAudit(t, created, "wechat")
}

func TestOAuthSignUpCountsTowardTheRegistrationLimit(t *testing.T) {
	db := setupOAuthSignUpTest(t)
	common.RegisterIPRateLimitEnabled, common.RegisterIPRateLimitNum, common.RegisterIPRateLimitMinutes = true, 2, 15
	oauth.Register("auth-flow-test", &authFlowTestOAuthProvider{})
	t.Cleanup(func() { oauth.Unregister("auth-flow-test") })
	// A network of its own, so earlier runs in this process have not counted.
	network := common.GetUUID()
	remoteAddr := fmt.Sprintf("[2001:db8:%s:%s::1]:4321", network[:4], network[4:8])
	router := gin.New()
	router.GET("/api/oauth/:provider", HandleOAuth)
	callback := func() *httptest.ResponseRecorder {
		state, _, err := model.CreateAuthFlow(model.AuthFlowCreate{
			Purpose: model.AuthFlowPurposeOAuth, Provider: "auth-flow-test", Intent: model.AuthFlowIntentLogin,
			Payload: `{}`, ExpiresAt: time.Now().Add(time.Minute),
		})
		require.NoError(t, err)
		request := httptest.NewRequest(http.MethodGet, "/api/oauth/auth-flow-test?state="+state+"&code=provider-code", nil)
		request.RemoteAddr = remoteAddr
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return recorder
	}

	response := callback()
	require.Contains(t, response.Body.String(), `"success":true`)
	var audits []model.AuditLog
	require.NoError(t, model.LOG_DB.Where("action = ?", "user.register").Find(&audits).Error)
	require.Len(t, audits, 1, "an OAuth sign-up is audited like a registration")
	assert.Equal(t, model.AuditCategoryLogin, audits[0].Category)
	// The audit holds the canonical address: no leading zeros in a group.
	assert.Equal(t, net.ParseIP(strings.Trim(strings.TrimSuffix(remoteAddr, ":4321"), "[]")).String(), audits[0].Ip)
	params, err := common.Marshal(audits[0].Other.Op.Params)
	require.NoError(t, err)
	assert.JSONEq(t, `{"method":"oauth:auth-flow-test","inviter_id":0}`, string(params))

	github := &oauth.GitHubProvider{}
	signUp := func(providerUserID string) (*model.User, error) {
		user, _, err := findOrCreateOAuthUser(oauthSignUpContext(remoteAddr), github, &oauth.OAuthUser{ProviderUserID: providerUserID}, &oauth.OAuthToken{}, "")
		return user, err
	}
	first, err := signUp("limit-github-1")
	require.NoError(t, err)
	_, err = signUp("limit-github-2")
	var limited *OAuthRegistrationRateLimitedError
	require.ErrorAs(t, err, &limited)
	assert.InDelta(t, 15*60, limited.RetryAfter, 1)
	existing, err := signUp("limit-github-1")
	require.NoError(t, err, "a login of an existing account never counts")
	assert.Equal(t, first.Id, existing.Id)

	response = callback()
	assert.Equal(t, http.StatusTooManyRequests, response.Code)
	assert.JSONEq(t, `{"success":false,"code":"REGISTER_RATE_LIMITED","message":"Too many registration attempts from your network. Please try again in 15 minutes.","message_key":"Too many registration attempts from your network. Please try again in {{minutes}} minutes.","message_params":{"minutes":15}}`, response.Body.String())
	assert.NotEmpty(t, response.Header().Get("Retry-After"))

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"success":true,"data":"limit-wechat"}`))
	}))
	t.Cleanup(upstream.Close)
	previousWeChat, previousAddress := common.WeChatAuthEnabled, common.WeChatServerAddress
	common.WeChatAuthEnabled, common.WeChatServerAddress = true, upstream.URL
	t.Cleanup(func() { common.WeChatAuthEnabled, common.WeChatServerAddress = previousWeChat, previousAddress })
	recorder := httptest.NewRecorder()
	wechat, _ := gin.CreateTestContext(recorder)
	wechat.Request = httptest.NewRequest(http.MethodGet, "/api/oauth/wechat?code=wechat-code", nil)
	wechat.Request.RemoteAddr = remoteAddr
	WeChatAuth(wechat)
	assert.Equal(t, http.StatusTooManyRequests, recorder.Code)
	assert.Contains(t, recorder.Body.String(), `"code":"REGISTER_RATE_LIMITED"`)
	var wechatUsers int64
	require.NoError(t, db.Model(&model.User{}).Where("wechat_id = ?", "limit-wechat").Count(&wechatUsers).Error)
	assert.Zero(t, wechatUsers)
}
