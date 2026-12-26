package controller

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// setupAdminUserTest promotes the enrolled operator to root and creates a
// managed common user for the administrative endpoints to act on.
func setupAdminUserTest(t *testing.T) (*model.User, service.AuthIdentity, *model.User) {
	t.Helper()
	operator, identity := setupSecurityEnrollmentTest(t)
	require.NoError(t, model.DB.Model(operator).Update("role", common.RoleRootUser).Error)
	require.NoError(t, model.PublishUserAuthCache(operator.Id))
	password, err := common.Password2Hash("managed-password")
	require.NoError(t, err)
	target := &model.User{Username: "managed-user", Password: password, Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1, AffCode: "managed-aff", GitHubId: "managed-github"}
	require.NoError(t, model.DB.Create(target).Error)
	return operator, identity, target
}

// adminUserRequest drives an admin user-management handler with the operator
// context that AdminAuth would have populated for a dashboard session.
func adminUserRequest(method, path, body, proof string, identity service.AuthIdentity, role int, params gin.Params, handler gin.HandlerFunc) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(response)
	c.Request = httptest.NewRequest(method, path, strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	if proof != "" {
		c.Request.Header.Set("X-Security-Proof", proof)
	}
	c.Params = params
	c.Set("id", identity.UserID)
	c.Set("username", "enrollment-user")
	c.Set("role", role)
	c.Set("session_id", identity.SessionID)
	c.Set("auth_version", identity.UserAuthVersion)
	c.Set("session_version", identity.SessionVersion)
	handler(c)
	return response
}

func TestAdminUserRiskOperationsRequireProofBeforeMutation(t *testing.T) {
	for _, test := range []struct {
		name, method, path string
		body               func(target *model.User) string
		params             func(target *model.User) gin.Params
		handler            gin.HandlerFunc
		unchanged          func(t *testing.T, target *model.User)
	}{
		{
			name: "hard delete", method: http.MethodDelete, path: "/api/user/:id", handler: DeleteUser,
			params: func(target *model.User) gin.Params { return gin.Params{{Key: "id", Value: fmt.Sprint(target.Id)}} },
			unchanged: func(t *testing.T, target *model.User) {
				_, err := model.GetUserById(target.Id, false)
				assert.NoError(t, err)
			},
		},
		{
			name: "manage disable", method: http.MethodPost, path: "/api/user/manage", handler: ManageUser,
			body: func(target *model.User) string { return fmt.Sprintf(`{"id":%d,"action":"disable"}`, target.Id) },
			unchanged: func(t *testing.T, target *model.User) {
				stored, err := model.GetUserById(target.Id, false)
				require.NoError(t, err)
				assert.Equal(t, common.UserStatusEnabled, stored.Status)
			},
		},
		{
			name: "manage promote", method: http.MethodPost, path: "/api/user/manage", handler: ManageUser,
			body: func(target *model.User) string { return fmt.Sprintf(`{"id":%d,"action":"promote"}`, target.Id) },
			unchanged: func(t *testing.T, target *model.User) {
				stored, err := model.GetUserById(target.Id, false)
				require.NoError(t, err)
				assert.Equal(t, common.RoleCommonUser, stored.Role)
			},
		},
		{
			name: "manage delete", method: http.MethodPost, path: "/api/user/manage", handler: ManageUser,
			body: func(target *model.User) string { return fmt.Sprintf(`{"id":%d,"action":"delete"}`, target.Id) },
			unchanged: func(t *testing.T, target *model.User) {
				_, err := model.GetUserById(target.Id, false)
				assert.NoError(t, err)
			},
		},
		{
			name: "password reset", method: http.MethodPut, path: "/api/user/", handler: UpdateUser,
			body: func(target *model.User) string {
				return fmt.Sprintf(`{"id":%d,"username":"managed-user","display_name":"Managed","password":"replacement-pass"}`, target.Id)
			},
			unchanged: func(t *testing.T, target *model.User) {
				stored, err := model.GetUserById(target.Id, true)
				require.NoError(t, err)
				assert.True(t, common.ValidatePasswordAndHash("managed-password", stored.Password))
			},
		},
		{
			name: "admin permission matrix", method: http.MethodPut, path: "/api/user/", handler: UpdateUser,
			body: func(target *model.User) string {
				return fmt.Sprintf(`{"id":%d,"username":"managed-user","display_name":"Managed","admin_permissions":{}}`, target.Id)
			},
			unchanged: func(t *testing.T, target *model.User) {
				stored, err := model.GetUserById(target.Id, false)
				require.NoError(t, err)
				assert.Equal(t, "", stored.DisplayName)
			},
		},
		{
			name: "create administrator", method: http.MethodPost, path: "/api/user/", handler: CreateUser,
			body: func(*model.User) string { return `{"username":"new-admin","password":"admin-password-1","role":10}` },
			unchanged: func(t *testing.T, _ *model.User) {
				var count int64
				require.NoError(t, model.DB.Model(&model.User{}).Where("username = ?", "new-admin").Count(&count).Error)
				assert.Zero(t, count)
			},
		},
		{
			name: "passkey reset", method: http.MethodDelete, path: "/api/user/:id/reset_passkey", handler: AdminResetPasskey,
			params: func(target *model.User) gin.Params { return gin.Params{{Key: "id", Value: fmt.Sprint(target.Id)}} },
			unchanged: func(t *testing.T, target *model.User) {
				_, err := model.GetPasskeyByUserID(target.Id)
				assert.NoError(t, err)
			},
		},
		{
			name: "two-factor disable", method: http.MethodDelete, path: "/api/user/:id/2fa", handler: AdminDisable2FA,
			params: func(target *model.User) gin.Params { return gin.Params{{Key: "id", Value: fmt.Sprint(target.Id)}} },
			unchanged: func(t *testing.T, target *model.User) {
				twoFA, err := model.GetTwoFAByUserId(target.Id)
				require.NoError(t, err)
				assert.True(t, twoFA.IsEnabled)
			},
		},
		{
			name: "built-in binding clear", method: http.MethodDelete, path: "/api/user/:id/bindings/:binding_type", handler: AdminClearUserBinding,
			params: func(target *model.User) gin.Params {
				return gin.Params{{Key: "id", Value: fmt.Sprint(target.Id)}, {Key: "binding_type", Value: "github"}}
			},
			unchanged: func(t *testing.T, target *model.User) {
				stored, err := model.GetUserById(target.Id, false)
				require.NoError(t, err)
				assert.Equal(t, "managed-github", stored.GitHubId)
			},
		},
		{
			name: "email change", method: http.MethodPut, path: "/api/user/:id/email", handler: AdminUpdateUserEmail,
			body:   func(*model.User) string { return `{"email":"replacement@example.com"}` },
			params: func(target *model.User) gin.Params { return gin.Params{{Key: "id", Value: fmt.Sprint(target.Id)}} },
			unchanged: func(t *testing.T, target *model.User) {
				stored, err := model.GetUserById(target.Id, false)
				require.NoError(t, err)
				assert.Empty(t, stored.Email)
			},
		},
		{
			name: "custom oauth unbind", method: http.MethodDelete, path: "/api/user/:id/oauth/bindings/:provider_id", handler: UnbindCustomOAuthByAdmin,
			params: func(target *model.User) gin.Params {
				return gin.Params{{Key: "id", Value: fmt.Sprint(target.Id)}, {Key: "provider_id", Value: "7"}}
			},
			unchanged: func(t *testing.T, target *model.User) {
				bindings, err := model.GetUserOAuthBindingsByUserId(target.Id)
				require.NoError(t, err)
				assert.Len(t, bindings, 1)
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, identity, target := setupAdminUserTest(t)
			require.NoError(t, model.DB.Create(&model.PasskeyCredential{UserID: target.Id, CredentialID: "managed-passkey", PublicKey: "public-key"}).Error)
			require.NoError(t, model.DB.Create(&model.TwoFA{UserId: target.Id, Secret: "JBSWY3DPEHPK3PXP", IsEnabled: true}).Error)
			require.NoError(t, model.DB.Create(&model.UserOAuthBinding{UserId: target.Id, ProviderId: 7, ProviderUserId: "provider-user"}).Error)
			var body string
			if test.body != nil {
				body = test.body(target)
			}
			var params gin.Params
			if test.params != nil {
				params = test.params(target)
			}
			response := adminUserRequest(test.method, test.path, body, "", identity, common.RoleRootUser, params, test.handler)
			var result securityEnrollmentResponse
			require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
			assert.Equal(t, http.StatusForbidden, response.Code)
			assert.Equal(t, "SECURITY_PROOF_REQUIRED", result.Code)
			test.unchanged(t, target)
			var flows int64
			require.NoError(t, model.DB.Model(&model.AuthFlow{}).Count(&flows).Error)
			assert.Zero(t, flows)
		})
	}
}

// An administrator (not root) exercises the routine paths without touching the
// Casbin policy store, which the security fixture does not provision.
func TestAdminUserRoutineEditsDoNotRequireProof(t *testing.T) {
	_, identity, target := setupAdminUserTest(t)
	response := adminUserRequest(http.MethodPut, "/api/user/", fmt.Sprintf(`{"id":%d,"username":"managed-user","display_name":"Renamed","group":"default"}`, target.Id), "", identity, common.RoleAdminUser, nil, UpdateUser)
	var result securityEnrollmentResponse
	require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
	require.True(t, result.Success, response.Body.String())
	stored, err := model.GetUserById(target.Id, true)
	require.NoError(t, err)
	assert.Equal(t, "Renamed", stored.DisplayName)
	assert.True(t, common.ValidatePasswordAndHash("managed-password", stored.Password))

	response = adminUserRequest(http.MethodPost, "/api/user/", `{"username":"new-member","password":"member-password-1","role":1}`, "", identity, common.RoleAdminUser, nil, CreateUser)
	require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
	require.True(t, result.Success, response.Body.String())
	var count int64
	require.NoError(t, model.DB.Model(&model.User{}).Where("username = ?", "new-member").Count(&count).Error)
	assert.EqualValues(t, 1, count)
}

func TestCreateUserRejectsNonStandardRole(t *testing.T) {
	_, identity, _ := setupAdminUserTest(t)
	for i, test := range []struct {
		name         string
		role         int
		operatorRole int
	}{
		{"between common and admin", 5, common.RoleAdminUser},
		{"negative", -1, common.RoleAdminUser},
		{"between admin and root", 99, common.RoleRootUser},
	} {
		t.Run(test.name, func(t *testing.T) {
			username := fmt.Sprintf("odd-role-%d", i)
			body := fmt.Sprintf(`{"username":%q,"password":"member-password-1","role":%d}`, username, test.role)
			response := adminUserRequest(http.MethodPost, "/api/user/", body, "", identity, test.operatorRole, nil, CreateUser)
			var result securityEnrollmentResponse
			require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
			assert.Equal(t, http.StatusOK, response.Code)
			assert.False(t, result.Success)
			assert.Empty(t, result.Code)
			var count int64
			require.NoError(t, model.DB.Model(&model.User{}).Where("username = ?", username).Count(&count).Error)
			assert.Zero(t, count)
		})
	}
}

func TestAdminUserProofIsBoundToTargetAndActionAndConsumedOnce(t *testing.T) {
	_, identity, target := setupAdminUserTest(t)
	other := &model.User{Username: "other-user", Password: target.Password, Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1, AffCode: "other-aff"}
	require.NoError(t, model.DB.Create(other).Error)
	disableTarget := service.VerificationOperation{Scope: service.VerificationScopeAdminUserManage, Context: []byte(fmt.Sprintf(`{"user_id":%d,"action":"disable"}`, target.Id))}
	proof := issueSecurityEnrollmentProof(t, identity, disableTarget, service.VerificationMethodPassword)

	for _, test := range []struct {
		name, body, code string
		params           gin.Params
		handler          gin.HandlerFunc
	}{
		{"different action", fmt.Sprintf(`{"id":%d,"action":"enable"}`, target.Id), "SECURITY_PROOF_CONTEXT_MISMATCH", nil, ManageUser},
		{"different user", fmt.Sprintf(`{"id":%d,"action":"disable"}`, other.Id), "SECURITY_PROOF_CONTEXT_MISMATCH", nil, ManageUser},
		{"different scope", "", "SECURITY_PROOF_SCOPE_MISMATCH", gin.Params{{Key: "id", Value: fmt.Sprint(target.Id)}}, DeleteUser},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := adminUserRequest(http.MethodPost, "/api/user/manage", test.body, proof, identity, common.RoleRootUser, test.params, test.handler)
			var result securityEnrollmentResponse
			require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
			assert.Equal(t, http.StatusForbidden, response.Code)
			assert.Equal(t, test.code, result.Code)
		})
	}
	for _, id := range []int{target.Id, other.Id} {
		stored, err := model.GetUserById(id, false)
		require.NoError(t, err)
		assert.Equal(t, common.UserStatusEnabled, stored.Status)
	}

	response := adminUserRequest(http.MethodPost, "/api/user/manage", fmt.Sprintf(`{"id":%d,"action":"disable"}`, target.Id), proof, identity, common.RoleRootUser, nil, ManageUser)
	var result securityEnrollmentResponse
	require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
	require.True(t, result.Success, response.Body.String())
	stored, err := model.GetUserById(target.Id, false)
	require.NoError(t, err)
	assert.Equal(t, common.UserStatusDisabled, stored.Status)
	var audit model.AuditLog
	require.NoError(t, model.LOG_DB.Where("action = ?", "user.manage").Last(&audit).Error)
	require.NotNil(t, audit.Other.Op)
	verificationMethod, err := common.Marshal(audit.Other.Op.Params["verification_method"])
	require.NoError(t, err)
	assert.JSONEq(t, `"password"`, string(verificationMethod))
	targetUserID, err := common.Marshal(audit.Other.Op.Params["target_user_id"])
	require.NoError(t, err)
	assert.JSONEq(t, fmt.Sprint(target.Id), string(targetUserID))
	auditJSON, err := common.Marshal(audit)
	require.NoError(t, err)
	assert.NotContains(t, string(auditJSON), proof)

	response = adminUserRequest(http.MethodPost, "/api/user/manage", fmt.Sprintf(`{"id":%d,"action":"disable"}`, target.Id), proof, identity, common.RoleRootUser, nil, ManageUser)
	require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
	assert.Equal(t, http.StatusForbidden, response.Code)
	assert.Equal(t, "SECURITY_PROOF_CONSUMED", result.Code)
}

func TestAdminUserBindingProofDistinguishesBuiltInAndCustomBindings(t *testing.T) {
	_, identity, target := setupAdminUserTest(t)
	require.NoError(t, model.DB.Create(&model.UserOAuthBinding{UserId: target.Id, ProviderId: 7, ProviderUserId: "provider-user"}).Error)
	custom := service.VerificationOperation{Scope: service.VerificationScopeAdminUserBindingClear, Context: []byte(fmt.Sprintf(`{"user_id":%d,"provider_id":7}`, target.Id))}
	proof := issueSecurityEnrollmentProof(t, identity, custom, service.VerificationMethodPassword)
	params := gin.Params{{Key: "id", Value: fmt.Sprint(target.Id)}, {Key: "binding_type", Value: "github"}}
	response := adminUserRequest(http.MethodDelete, "/api/user/:id/bindings/:binding_type", "", proof, identity, common.RoleRootUser, params, AdminClearUserBinding)
	var result securityEnrollmentResponse
	require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
	assert.Equal(t, "SECURITY_PROOF_CONTEXT_MISMATCH", result.Code)
	stored, err := model.GetUserById(target.Id, false)
	require.NoError(t, err)
	assert.Equal(t, "managed-github", stored.GitHubId)

	params = gin.Params{{Key: "id", Value: fmt.Sprint(target.Id)}, {Key: "provider_id", Value: "7"}}
	response = adminUserRequest(http.MethodDelete, "/api/user/:id/oauth/bindings/:provider_id", "", proof, identity, common.RoleRootUser, params, UnbindCustomOAuthByAdmin)
	require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
	require.True(t, result.Success, response.Body.String())
	bindings, err := model.GetUserOAuthBindingsByUserId(target.Id)
	require.NoError(t, err)
	assert.Empty(t, bindings)
	var audit model.AuditLog
	require.NoError(t, model.LOG_DB.Where("action = ?", "user.binding_clear").Last(&audit).Error)
	require.NotNil(t, audit.Other.Op)
	providerID, err := common.Marshal(audit.Other.Op.Params["provider_id"])
	require.NoError(t, err)
	assert.JSONEq(t, "7", string(providerID))
}

func TestAdminUserVerificationPolicy(t *testing.T) {
	t.Run("requires an administrator", func(t *testing.T) {
		_, identity := setupSecurityEnrollmentTest(t)
		_, err := service.GetVerificationRequirements(identity, service.VerificationScopeAdminUserDelete)
		assert.ErrorIs(t, err, service.ErrVerificationForbidden)
	})
	t.Run("falls back to the password without a second factor", func(t *testing.T) {
		_, identity, _ := setupAdminUserTest(t)
		requirements, err := service.GetVerificationRequirements(identity, service.VerificationScopeAdminUserDelete)
		require.NoError(t, err)
		assert.Equal(t, []service.VerificationMethodOption{{Method: service.VerificationMethodPassword, Available: true}}, requirements.Methods)
	})
	t.Run("prefers an enrolled second factor", func(t *testing.T) {
		operator, identity, _ := setupAdminUserTest(t)
		require.NoError(t, model.DB.Create(&model.TwoFA{UserId: operator.Id, Secret: "JBSWY3DPEHPK3PXP", IsEnabled: true}).Error)
		requirements, err := service.GetVerificationRequirements(identity, service.VerificationScopeAdminUserManage)
		require.NoError(t, err)
		assert.Equal(t, []service.VerificationMethodOption{{Method: service.VerificationMethodTwoFA, Available: true}}, requirements.Methods)
	})
	t.Run("a legacy token cannot present a proof", func(t *testing.T) {
		operator, identity, target := setupAdminUserTest(t)
		require.NoError(t, model.DB.Model(operator).Update("access_token", "legacy-admin-token").Error)
		proof := issueSecurityEnrollmentProof(t, identity, service.VerificationOperation{Scope: service.VerificationScopeAdminUserDelete, Context: []byte(fmt.Sprintf(`{"user_id":%d}`, target.Id))}, service.VerificationMethodPassword)
		response := accessTokenRequest(newAccessTokenTestRouter(), http.MethodDelete, fmt.Sprintf("/api/user/%d", target.Id), "legacy-admin-token", proof, "")
		assert.Equal(t, http.StatusForbidden, response.Code)
		assert.Equal(t, "SECURITY_PROOF_INVALID", decodeSecurityEnrollmentResponse(t, response).Code)
		_, err := model.GetUserById(target.Id, false)
		assert.NoError(t, err)
	})
	t.Run("a user:write token completes the deletion on its own proof", func(t *testing.T) {
		operator, _, target := setupAdminUserTest(t)
		// A hard delete removes the user's authorization rows in its transaction.
		require.NoError(t, model.DB.AutoMigrate(&model.ExternalIdentityClaim{}, &model.Token{}, &model.CasbinRule{}))
		raw, _ := createScopedAccessToken(t, operator.Id, 0, "user:write")
		router := newAccessTokenTestRouter()
		response := accessTokenRequest(router, http.MethodPost, "/api/verify", raw, "", fmt.Sprintf(`{"scope":"admin.user.delete","method":"password","password":"enrollment-password","context":{"user_id":%d}}`, target.Id))
		body := decodeSecurityEnrollmentResponse(t, response)
		require.True(t, body.Success, body.Message)
		var proof service.SecurityProof
		require.NoError(t, common.Unmarshal(body.Data, &proof))

		response = accessTokenRequest(router, http.MethodDelete, fmt.Sprintf("/api/user/%d", target.Id), raw, proof.ProofToken, "")
		body = decodeSecurityEnrollmentResponse(t, response)
		require.True(t, body.Success, body.Message)
		_, err := model.GetUserById(target.Id, true)
		assert.Error(t, err)
		var audit model.AuditLog
		require.NoError(t, model.LOG_DB.Where("action = ?", "user.delete").Last(&audit).Error)
		assert.Equal(t, "access_token", audit.AuthMethod)
		auditJSON, err := common.Marshal(audit)
		require.NoError(t, err)
		for _, secret := range []string{raw, proof.ProofToken, "enrollment-password"} {
			assert.NotContains(t, string(auditJSON), secret)
		}
	})
	t.Run("a user:read token cannot obtain a proof", func(t *testing.T) {
		operator, _, target := setupAdminUserTest(t)
		raw, _ := createScopedAccessToken(t, operator.Id, 0, "user:read")
		response := accessTokenRequest(newAccessTokenTestRouter(), http.MethodPost, "/api/verify", raw, "", fmt.Sprintf(`{"scope":"admin.user.delete","method":"password","password":"enrollment-password","context":{"user_id":%d}}`, target.Id))
		assert.Equal(t, http.StatusForbidden, response.Code)
		assert.Equal(t, "SECURITY_ACTION_FORBIDDEN", decodeSecurityEnrollmentResponse(t, response).Code)
		var flows int64
		require.NoError(t, model.DB.Model(&model.AuthFlow{}).Count(&flows).Error)
		assert.Zero(t, flows)
	})
}

// A proof to create a full admin cannot create a deputy admin and the other
// way round, and the conversion actions need a proof for exactly that action.
func TestAdminUserProofsBindTheAdminKind(t *testing.T) {
	_, identity, target := setupAdminUserTest(t)
	require.NoError(t, model.DB.AutoMigrate(&model.CasbinRule{}, &model.AuthzRole{}))
	previousMaster := common.IsMasterNode
	common.IsMasterNode = true
	t.Cleanup(func() { common.IsMasterNode = previousMaster })
	require.NoError(t, authz.Init(model.DB))

	for _, context := range []string{`{"role":10}`, `{"role":100}`, `{"role":10,"admin_role":"deputy"}`} {
		_, err := service.BindVerificationOperation(service.VerificationOperation{Scope: service.VerificationScopeAdminUserCreate, Context: []byte(context)})
		assert.NoError(t, err, context)
	}
	for _, context := range []string{
		`{"role":100,"admin_role":"deputy"}`, `{"role":10,"admin_role":"admin"}`, `{"role":10,"admin_role":""}`,
		`{"admin_role":"deputy"}`, `{"role":10,"admin_role":"deputy","extra":1}`, `{"role":10,"extra":"deputy"}`,
	} {
		_, err := service.BindVerificationOperation(service.VerificationOperation{Scope: service.VerificationScopeAdminUserCreate, Context: []byte(context)})
		assert.ErrorIs(t, err, service.ErrVerificationContextInvalid, context)
	}

	createProof := func(context string) string {
		return issueSecurityEnrollmentProof(t, identity, service.VerificationOperation{Scope: service.VerificationScopeAdminUserCreate, Context: []byte(context)}, service.VerificationMethodPassword)
	}
	const adminBody = `{"username":"proof-admin","password":"admin-password-1","role":10}`
	const deputyBody = `{"username":"proof-deputy","password":"admin-password-1","role":10,"admin_role":"deputy"}`
	for _, test := range []struct{ name, body, context string }{
		{"admin proof for a deputy", deputyBody, `{"role":10}`},
		{"deputy proof for an admin", adminBody, `{"role":10,"admin_role":"deputy"}`},
	} {
		response := adminUserRequest(http.MethodPost, "/api/user/", test.body, createProof(test.context), identity, common.RoleRootUser, nil, CreateUser)
		assert.Equal(t, http.StatusForbidden, response.Code, test.name)
		assert.Equal(t, "SECURITY_PROOF_CONTEXT_MISMATCH", decodeSecurityEnrollmentResponse(t, response).Code, test.name)
	}
	var count int64
	require.NoError(t, model.DB.Model(&model.User{}).Where("username IN ?", []string{"proof-admin", "proof-deputy"}).Count(&count).Error)
	assert.Zero(t, count)
	response := adminUserRequest(http.MethodPost, "/api/user/", deputyBody, createProof(`{"role":10,"admin_role":"deputy"}`), identity, common.RoleRootUser, nil, CreateUser)
	require.True(t, decodeSecurityEnrollmentResponse(t, response).Success, response.Body.String())
	var deputy model.User
	require.NoError(t, model.DB.Where("username = ?", "proof-deputy").First(&deputy).Error)
	isDeputy, err := authz.IsDeputy(deputy.Id)
	require.NoError(t, err)
	assert.True(t, isDeputy)

	manageProof := func(userID int, action string) string {
		return issueSecurityEnrollmentProof(t, identity, service.VerificationOperation{Scope: service.VerificationScopeAdminUserManage, Context: []byte(fmt.Sprintf(`{"user_id":%d,"action":%q}`, userID, action))}, service.VerificationMethodPassword)
	}
	for _, test := range []struct {
		name, action, provedAction string
		userID                     int
	}{
		{"promote proof for set_deputy", "set_deputy", "promote", target.Id},
		{"set_admin proof for set_deputy", "set_deputy", "set_admin", target.Id},
		{"set_deputy proof for promote", "promote", "set_deputy", target.Id},
		{"set_deputy proof for set_admin", "set_admin", "set_deputy", deputy.Id},
	} {
		response := adminUserRequest(http.MethodPost, "/api/user/manage", fmt.Sprintf(`{"id":%d,"action":%q}`, test.userID, test.action), manageProof(test.userID, test.provedAction), identity, common.RoleRootUser, nil, ManageUser)
		assert.Equal(t, http.StatusForbidden, response.Code, test.name)
		assert.Equal(t, "SECURITY_PROOF_CONTEXT_MISMATCH", decodeSecurityEnrollmentResponse(t, response).Code, test.name)
	}
	stored, err := model.GetUserById(target.Id, false)
	require.NoError(t, err)
	assert.Equal(t, common.RoleCommonUser, stored.Role)
	for userID, want := range map[int]bool{target.Id: false, deputy.Id: true} {
		isDeputy, err := authz.IsDeputy(userID)
		require.NoError(t, err)
		assert.Equal(t, want, isDeputy)
	}
	response = adminUserRequest(http.MethodPost, "/api/user/manage", fmt.Sprintf(`{"id":%d,"action":"set_deputy"}`, target.Id), manageProof(target.Id, "set_deputy"), identity, common.RoleRootUser, nil, ManageUser)
	require.True(t, decodeSecurityEnrollmentResponse(t, response).Success, response.Body.String())
	isDeputy, err = authz.IsDeputy(target.Id)
	require.NoError(t, err)
	assert.True(t, isDeputy)
}

// changeUserEmail sends the request of an administrator, with a proof for
// exactly this change unless another one is given.
func changeUserEmail(t *testing.T, identity service.AuthIdentity, role, userID int, email string, proof ...string) (*httptest.ResponseRecorder, securityEnrollmentResponse) {
	t.Helper()
	if len(proof) == 0 {
		context, err := common.Marshal(service.AdminUserEmailContext{UserID: userID, Email: email})
		require.NoError(t, err)
		proof = []string{issueSecurityEnrollmentProof(t, identity, service.VerificationOperation{Scope: service.VerificationScopeAdminUserEmailUpdate, Context: context}, service.VerificationMethodPassword)}
	}
	body, err := common.Marshal(map[string]string{"email": email})
	require.NoError(t, err)
	response := adminUserRequest(http.MethodPut, "/api/user/:id/email", string(body), proof[0], identity, role, gin.Params{{Key: "id", Value: fmt.Sprint(userID)}}, AdminUpdateUserEmail)
	return response, decodeSecurityEnrollmentResponse(t, response)
}

func TestAdminUpdateUserEmailRefusals(t *testing.T) {
	operator, identity, target := setupAdminUserTest(t)
	previousQQ := common.EmailQQNumericOnlyEnabled
	common.EmailQQNumericOnlyEnabled = true
	t.Cleanup(func() { common.EmailQQNumericOnlyEnabled = previousQQ })
	require.NoError(t, model.DB.Model(target).Update("email", "100000001@qq.com").Error)
	createUser := func(name string, role int, email string) *model.User {
		user := &model.User{Username: name, Password: target.Password, Role: role, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1, AffCode: name, Email: email}
		require.NoError(t, model.DB.Create(user).Error)
		return user
	}
	neighbour := createUser("neighbour", common.RoleCommonUser, "100000002@qq.com")
	peer := createUser("peer-admin", common.RoleAdminUser, "100000003@qq.com")
	// The address of a deleted account stays taken, as for every other binding.
	deleted := createUser("deleted-user", common.RoleCommonUser, "100000004@qq.com")
	require.NoError(t, model.DB.Delete(deleted).Error)
	proofFor := func(scope, context string) string {
		return issueSecurityEnrollmentProof(t, identity, service.VerificationOperation{Scope: scope, Context: []byte(context)}, service.VerificationMethodPassword)
	}

	for _, test := range []struct {
		name, email   string
		role          int
		target        *model.User
		proof         []string
		code, message string
	}{
		{name: "same level", email: "100000009@qq.com", role: common.RoleAdminUser, target: peer, message: "No permission to update users of same or higher permission level"},
		{name: "higher level", email: "100000009@qq.com", role: common.RoleAdminUser, target: operator, message: "No permission to update users of same or higher permission level"},
		{name: "oneself", email: "100000009@qq.com", role: common.RoleRootUser, target: operator, message: "Change your own email address in Security & Access."},
		{name: "not an address", email: "someone", role: common.RoleRootUser, target: target, proof: []string{""}, code: "EMAIL_ADDRESS_REJECTED"},
		{name: "QQ alias", email: "someone@qq.com", role: common.RoleRootUser, target: target, proof: []string{""}, code: "EMAIL_ADDRESS_REJECTED", message: service.ErrAccountEmailQQNumberRequired.Error()},
		{name: "address of another user", email: "100000002@QQ.com", role: common.RoleRootUser, target: target, code: "EMAIL_ALREADY_TAKEN"},
		{name: "address of a deleted user", email: "100000004@qq.com", role: common.RoleRootUser, target: target, code: "EMAIL_ALREADY_TAKEN"},
		{name: "proof for another address", email: "100000009@qq.com", role: common.RoleRootUser, target: target, code: "SECURITY_PROOF_CONTEXT_MISMATCH",
			proof: []string{proofFor(service.VerificationScopeAdminUserEmailUpdate, fmt.Sprintf(`{"user_id":%d,"email":"100000008@qq.com"}`, target.Id))}},
		{name: "proof for removing the address", email: "100000009@qq.com", role: common.RoleRootUser, target: target, code: "SECURITY_PROOF_CONTEXT_MISMATCH",
			proof: []string{proofFor(service.VerificationScopeAdminUserEmailUpdate, fmt.Sprintf(`{"user_id":%d,"email":""}`, target.Id))}},
		{name: "proof for another user", email: "100000009@qq.com", role: common.RoleRootUser, target: target, code: "SECURITY_PROOF_CONTEXT_MISMATCH",
			proof: []string{proofFor(service.VerificationScopeAdminUserEmailUpdate, fmt.Sprintf(`{"user_id":%d,"email":"100000009@qq.com"}`, neighbour.Id))}},
		{name: "proof for another operation", email: "100000009@qq.com", role: common.RoleRootUser, target: target, code: "SECURITY_PROOF_SCOPE_MISMATCH",
			proof: []string{proofFor(service.VerificationScopeAdminUserUpdate, fmt.Sprintf(`{"user_id":%d}`, target.Id))}},
	} {
		t.Run(test.name, func(t *testing.T) {
			before, err := model.GetUserById(test.target.Id, false)
			require.NoError(t, err)
			response, result := changeUserEmail(t, identity, test.role, test.target.Id, test.email, test.proof...)
			assert.False(t, result.Success, response.Body.String())
			assert.Equal(t, test.code, result.Code)
			if test.message != "" {
				assert.Equal(t, test.message, result.Message)
			}
			after, err := model.GetUserById(test.target.Id, false)
			require.NoError(t, err)
			assert.Equal(t, before.Email, after.Email)
		})
	}
	// A body without the field is a mistake, not the wish to remove the address.
	response := adminUserRequest(http.MethodPut, "/api/user/:id/email", `{}`, proofFor(service.VerificationScopeAdminUserEmailUpdate, fmt.Sprintf(`{"user_id":%d,"email":""}`, target.Id)), identity, common.RoleRootUser, gin.Params{{Key: "id", Value: fmt.Sprint(target.Id)}}, AdminUpdateUserEmail)
	assert.Equal(t, "Invalid parameters", decodeSecurityEnrollmentResponse(t, response).Message)
	var audits int64
	require.NoError(t, model.LOG_DB.Model(&model.AuditLog{}).Where("action = ?", "user.email_change").Count(&audits).Error)
	assert.Zero(t, audits)
	for _, context := range []string{`{"user_id":2}`, `{"user_id":2,"email":null}`, `{"user_id":2,"email":7}`, `{"user_id":0,"email":""}`, `{"user_id":2,"email":"someone"}`, `{"user_id":2,"email":"","extra":1}`} {
		_, err := service.BindVerificationOperation(service.VerificationOperation{Scope: service.VerificationScopeAdminUserEmailUpdate, Context: []byte(context)})
		assert.ErrorIs(t, err, service.ErrVerificationContextInvalid, context)
	}
}

func TestAdminUpdateUserEmailReplacesTheOldAddress(t *testing.T) {
	_, identity, target := setupAdminUserTest(t)
	require.NoError(t, model.DB.AutoMigrate(&model.PasswordResetToken{}))
	mailbox := newSecurityMailbox(t)
	mails := func(receiver string) string {
		mailbox.mutex.Lock()
		defer mailbox.mutex.Unlock()
		return strings.Join(mailbox.mail[receiver], "\n")
	}
	const oldEmail, newEmail = "100000001@example.com", "200000002@example.com"
	setting, err := common.Marshal(dto.UserSetting{Language: "zhCN"})
	require.NoError(t, err)
	require.NoError(t, model.DB.Model(target).Updates(map[string]any{"email": oldEmail, "setting": string(setting)}).Error)
	stored := func() *model.User {
		user, err := model.GetUserById(target.Id, true)
		require.NoError(t, err)
		return user
	}

	// What the old mailbox could still be used for: a reset link and a change of
	// the address the user started on the security page.
	token, _, err := model.IssuePasswordResetToken(stored(), time.Hour, time.Now())
	require.NoError(t, err)
	bundle, err := service.CreateLoginSession(target.Id, "password", "127.0.0.1", "managed-user")
	require.NoError(t, err)
	targetIdentity, err := service.ParseAccessToken(bundle.AccessToken)
	require.NoError(t, err)
	flow := startSecurityEmailBinding(t, targetIdentity, "300000003@example.com", service.VerificationMethodPassword)

	response, result := changeUserEmail(t, identity, common.RoleRootUser, target.Id, " 200000002@Example.com ")
	require.True(t, result.Success, response.Body.String())
	assert.JSONEq(t, `{"email":"200000002@example.com"}`, string(result.Data))
	assert.Equal(t, newEmail, stored().Email)

	_, _, refusal, err := model.CheckPasswordResetToken(token, "", time.Now())
	require.NoError(t, err)
	require.NotNil(t, refusal)
	assert.Equal(t, model.PasswordResetMismatchEmailChanged, refusal.Detail)
	_, err = service.FinishEmailBinding(targetIdentity, flow.FlowToken, mailbox.code(t, "300000003@example.com"), mailbox.code(t, oldEmail))
	assert.ErrorIs(t, err, model.ErrAccountBindingChanged)
	assert.Equal(t, newEmail, stored().Email)
	_, _, err = service.ValidateLoginSession(targetIdentity)
	assert.NoError(t, err, "the user stays signed in")

	// The notice is written in the user's language and names no address.
	require.Eventually(t, func() bool {
		return strings.Contains(mails(oldEmail), "您的账户安全设置有变动：管理员更换了您账户的邮箱地址。")
	}, 10*time.Second, 10*time.Millisecond)
	assert.Contains(t, mails(oldEmail), "如果您没有要求更改，请马上联系管理员。")
	assert.NotContains(t, mails(oldEmail), "200000002")
	assert.Empty(t, mails(newEmail))

	var audit model.AuditLog
	require.NoError(t, model.LOG_DB.Where("action = ?", "user.email_change").Last(&audit).Error)
	assert.Equal(t, identity.UserID, audit.UserId)
	require.NotNil(t, audit.Other.Op)
	params, err := common.Marshal(audit.Other.Op.Params)
	require.NoError(t, err)
	assert.JSONEq(t, fmt.Sprintf(`{"username":"managed-user","id":%d,"target_user_id":%d,"from":"10***01@example.com","to":"20***02@example.com","verification_method":"password"}`, target.Id, target.Id), string(params))
	auditJSON, err := common.Marshal(audit)
	require.NoError(t, err)
	assert.NotContains(t, string(auditJSON), oldEmail)
	assert.NotContains(t, string(auditJSON), newEmail)

	// The same address again changes nothing, removing it works like a change,
	// and a mail server that hangs up stops neither.
	broken, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = broken.Close() })
	noticeRefused := make(chan struct{})
	go func() {
		defer close(noticeRefused)
		if connection, err := broken.Accept(); err == nil {
			_ = connection.Close()
		}
	}()
	common.SMTPPort = broken.Addr().(*net.TCPAddr).Port
	for _, step := range []struct {
		email  string
		audits int64
		last   string
	}{{newEmail, 1, "20***02@example.com"}, {"", 2, "-"}, {"", 2, "-"}} {
		response, result = changeUserEmail(t, identity, common.RoleRootUser, target.Id, step.email)
		require.True(t, result.Success, response.Body.String())
		assert.Equal(t, step.email, stored().Email)
		var rows []model.AuditLog
		require.NoError(t, model.LOG_DB.Where("action = ?", "user.email_change").Order("id").Find(&rows).Error)
		require.Len(t, rows, int(step.audits))
		to, err := common.Marshal(rows[len(rows)-1].Other.Op.Params["to"])
		require.NoError(t, err)
		assert.JSONEq(t, fmt.Sprintf("%q", step.last), string(to))
	}
	select {
	case <-noticeRefused:
	case <-time.After(10 * time.Second):
		t.Error("no notice was sent for the removed address")
	}
}

func TestAdminUpdateUserEmailConcurrentClaimsHaveOneOwner(t *testing.T) {
	_, identity, target := setupAdminUserTest(t)
	other := &model.User{Username: "other-user", Password: target.Password, Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1, AffCode: "other-aff"}
	require.NoError(t, model.DB.Create(other).Error)
	const email = "shared@example.com"
	start, results := make(chan struct{}), make(chan securityEnrollmentResponse, 2)
	for _, id := range []int{target.Id, other.Id} {
		proof := issueSecurityEnrollmentProof(t, identity, service.VerificationOperation{Scope: service.VerificationScopeAdminUserEmailUpdate, Context: []byte(fmt.Sprintf(`{"user_id":%d,"email":%q}`, id, email))}, service.VerificationMethodPassword)
		go func() {
			<-start
			response := adminUserRequest(http.MethodPut, "/api/user/:id/email", fmt.Sprintf(`{"email":%q}`, email), proof, identity, common.RoleRootUser, gin.Params{{Key: "id", Value: fmt.Sprint(id)}}, AdminUpdateUserEmail)
			var result securityEnrollmentResponse
			_ = common.Unmarshal(response.Body.Bytes(), &result)
			results <- result
		}()
	}
	close(start)
	first, second := <-results, <-results
	if !first.Success {
		first, second = second, first
	}
	assert.True(t, first.Success, first.Message)
	assert.Equal(t, "EMAIL_ALREADY_TAKEN", second.Code, second.Message)
	var owners int64
	require.NoError(t, model.DB.Model(&model.User{}).Where("email = ?", email).Count(&owners).Error)
	assert.EqualValues(t, 1, owners)
}

// "Manage bindings" can remove an address as well. Followed by a new address,
// that is the same takeover in two steps: the old mailbox hears of it and the
// audit log names the old address all the same.
func TestAdminUnbindingAnEmailLeavesTheTracesOfAChange(t *testing.T) {
	_, identity, target := setupAdminUserTest(t)
	mailbox := newSecurityMailbox(t)
	server := miniredis.RunT(t)
	previousRDB := common.RDB
	common.RDB, common.RedisEnabled = redis.NewClient(&redis.Options{Addr: server.Addr(), MaxRetries: -1}), true
	t.Cleanup(func() { _ = common.RDB.Close(); common.RDB = previousRDB })
	const oldEmail, newEmail = "100000001@example.com", "200000002@example.com"
	require.NoError(t, model.DB.Model(target).Update("email", oldEmail).Error)
	// Notices such as quota warnings go to the cached address.
	addresses := func() []string {
		stored, err := model.GetUserById(target.Id, false)
		require.NoError(t, err)
		cached, err := model.GetUserCache(target.Id)
		require.NoError(t, err)
		return []string{stored.Email, cached.Email}
	}
	require.Equal(t, []string{oldEmail, oldEmail}, addresses())

	unbind := func() {
		proof := issueSecurityEnrollmentProof(t, identity, service.VerificationOperation{Scope: service.VerificationScopeAdminUserBindingClear, Context: []byte(fmt.Sprintf(`{"user_id":%d,"binding_type":"email"}`, target.Id))}, service.VerificationMethodPassword)
		response := adminUserRequest(http.MethodDelete, "/api/user/:id/bindings/:binding_type", "", proof, identity, common.RoleRootUser, gin.Params{{Key: "id", Value: fmt.Sprint(target.Id)}, {Key: "binding_type", Value: "email"}}, AdminClearUserBinding)
		require.True(t, decodeSecurityEnrollmentResponse(t, response).Success, response.Body.String())
		assert.Equal(t, []string{"", ""}, addresses())
	}
	unbind()
	unbind() // nothing left to remove, nothing to report
	response, result := changeUserEmail(t, identity, common.RoleRootUser, target.Id, newEmail)
	require.True(t, result.Success, response.Body.String())
	assert.Equal(t, []string{newEmail, newEmail}, addresses())

	var mail string
	require.Eventually(t, func() bool {
		mailbox.mutex.Lock()
		defer mailbox.mutex.Unlock()
		mail = strings.Join(mailbox.mail[oldEmail], "\n")
		return mail != ""
	}, 10*time.Second, 10*time.Millisecond, "the old mailbox hears of the removal")
	assert.Equal(t, 1, strings.Count(mail, "An administrator removed the email address of your account"))
	// The reader did not do it, an administrator did.
	assert.Contains(t, mail, "If you did not ask for this, contact your administrator right away.")
	assert.NotContains(t, mail, "If you did not make this change")

	var audits []model.AuditLog
	require.NoError(t, model.LOG_DB.Where("action IN ?", []string{"user.email_change", "user.binding_clear"}).Order("id").Find(&audits).Error)
	require.Len(t, audits, 2)
	for i, want := range []string{`"from":"10***01@example.com","to":"-"`, `"from":"-","to":"20***02@example.com"`} {
		params, err := common.Marshal(audits[i].Other.Op.Params)
		require.NoError(t, err)
		assert.JSONEq(t, fmt.Sprintf(`{"username":"managed-user","id":%d,"target_user_id":%d,%s,"verification_method":"password"}`, target.Id, target.Id, want), string(params))
	}
}

// afterNextRead runs meanwhile right after the next read of table, where the
// change of another request can get in between.
func afterNextRead(t *testing.T, table string, meanwhile func()) {
	t.Helper()
	done := false
	require.NoError(t, model.DB.Callback().Query().After("gorm:query").Register("test:meanwhile", func(tx *gorm.DB) {
		if !done && tx.Statement.Table == table {
			done = true
			meanwhile()
		}
	}))
	t.Cleanup(func() { assert.True(t, done, "nothing read %s", table) })
}

// Requests that read the account before an administrator changed the address
// and write it afterwards do not bring the old address back.
func TestAdminUpdateUserEmailOutlivesOverlappingWrites(t *testing.T) {
	const oldEmail, newEmail = "100000001@example.com", "200000002@example.com"
	t.Run("another administrator disables the account", func(t *testing.T) {
		_, identity, target := setupAdminUserTest(t)
		require.NoError(t, model.DB.AutoMigrate(&model.InviteAbuseBan{}))
		require.NoError(t, model.DB.Model(target).Update("email", oldEmail).Error)
		proof := issueSecurityEnrollmentProof(t, identity, service.VerificationOperation{Scope: service.VerificationScopeAdminUserManage, Context: []byte(fmt.Sprintf(`{"user_id":%d,"action":"disable"}`, target.Id))}, service.VerificationMethodPassword)
		afterNextRead(t, "users", func() {
			_, err := model.ReplaceUserEmail(target.Id, newEmail)
			require.NoError(t, err)
		})
		response := adminUserRequest(http.MethodPost, "/api/user/manage", fmt.Sprintf(`{"id":%d,"action":"disable"}`, target.Id), proof, identity, common.RoleRootUser, nil, ManageUser)
		require.True(t, decodeSecurityEnrollmentResponse(t, response).Success, response.Body.String())
		stored, err := model.GetUserById(target.Id, false)
		require.NoError(t, err)
		assert.Equal(t, common.UserStatusDisabled, stored.Status)
		assert.Equal(t, newEmail, stored.Email)
	})
	t.Run("the user finishes an email binding", func(t *testing.T) {
		_, _, target := setupAdminUserTest(t)
		mailbox := newSecurityMailbox(t)
		require.NoError(t, model.DB.Model(target).Update("email", oldEmail).Error)
		bundle, err := service.CreateLoginSession(target.Id, "password", "127.0.0.1", "managed-user")
		require.NoError(t, err)
		identity, err := service.ParseAccessToken(bundle.AccessToken)
		require.NoError(t, err)
		flow := startSecurityEmailBinding(t, identity, "300000003@example.com", service.VerificationMethodPassword)

		change := model.DB.Begin()
		require.NoError(t, change.Error)
		require.NoError(t, change.Model(&model.User{}).Where("id = ?", target.Id).Update("email", newEmail).Error)
		commit := func() { require.NoError(t, change.Commit().Error) }
		if common.UsingMainDatabase(common.DatabaseTypeSQLite) {
			commit() // it lets no second writing transaction begin before
		} else {
			// On MySQL this read fixes what plain reads of the transaction see.
			afterNextRead(t, "auth_flows", commit)
		}
		_, err = model.CompleteEmailBinding(identity, flow.FlowToken, "300000003@example.com", mailbox.code(t, "300000003@example.com"), mailbox.code(t, oldEmail))
		assert.ErrorIs(t, err, model.ErrAccountBindingChanged)
		stored, err := model.GetUserById(target.Id, false)
		require.NoError(t, err)
		assert.Equal(t, newEmail, stored.Email)
	})
}
