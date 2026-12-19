package router

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/QuantumNous/new-api/service/fingerprint"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/sumdb/note"
	"gorm.io/gorm"
)

// accessTokenExemptRoutes are /api routes that never reach dashboard
// authentication, so a personal access token has no rule to satisfy there.
var accessTokenExemptRoutes = []string{
	// Anonymous pages and setup.
	"GET /api/setup",
	"POST /api/setup",
	"GET /api/status",
	"GET /api/uptime/status",
	"GET /api/notice",
	"GET /api/notice/popup",
	"GET /api/notice/image/:name",
	"GET /api/user-agreement",
	"GET /api/privacy-policy",
	"GET /api/about",
	"GET /api/home_page_content",
	"GET /api/ratio_config",
	"GET /api/user/groups",

	// Anonymous account entry points.
	"GET /api/captcha",
	"GET /api/verification",
	"GET /api/reset_password",
	"POST /api/user/reset",
	"POST /api/user/register",
	"GET /api/user/login/encryption-key",
	"POST /api/user/login",
	"POST /api/user/login/2fa",
	"POST /api/user/login/verify",
	"POST /api/user/login/passkey/begin",
	"POST /api/user/login/passkey/finish",
	"POST /api/user/passkey/login/begin",
	"POST /api/user/passkey/login/finish",
	"GET /api/oauth/wechat",
	"GET /api/oauth/telegram/login",
	"GET /api/oauth/telegram/bind/:flow_token",

	// Browser session cookie endpoints.
	"POST /api/user/auth/refresh",
	"POST /api/user/auth/logout",

	// Payment callbacks.
	"POST /api/stripe/webhook",
	"POST /api/creem/webhook",
	"POST /api/waffo/webhook",
	"POST /api/waffo-pancake/webhook/:env",
	"GET /api/user/epay/notify",
	"POST /api/user/epay/notify",
	"GET /api/subscription/epay/notify",
	"POST /api/subscription/epay/notify",
	"GET /api/subscription/epay/return",
	"POST /api/subscription/epay/return",

	// API key authentication (TokenAuthReadOnly).
	"GET /api/usage/token/",
	"GET /api/log/token",
}

// accessTokenHelperRoutes are declared through handlePermissionRoute outside
// channelPermissionRoutes.
var accessTokenHelperRoutes = map[string]authz.Permission{
	"GET /api/task_plugin_options":       authz.TaskPluginBind,
	"GET /api/audit":                     authz.AuditRead,
	"GET /api/user/topup":                authz.BillingRead,
	"POST /api/user/topup/complete":      authz.BillingWrite,
	"GET /api/user/invite_abuse/preview": authz.BillingRead,
}

// newAccessTokenScopeTestEngine registers the production routes after the
// given engine middlewares.
func newAccessTokenScopeTestEngine(t *testing.T, middlewares ...gin.HandlerFunc) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(middlewares...)
	// A permission route that is also in the static table panics here.
	require.NotPanics(t, func() {
		SetApiRouter(engine)
		SetDashboardRouter(engine)
		SetRelayRouter(engine)
		SetTaskPluginProtocolRouter(engine)
		SetVideoRouter(engine)
		SetTaskRouter(engine)
	})
	return engine
}

func TestAccessTokenRouteRulesCoverEveryDashboardRoute(t *testing.T) {
	engine := newAccessTokenScopeTestEngine(t)
	exempt := map[string]bool{}
	for _, key := range accessTokenExemptRoutes {
		exempt[key] = true
	}
	registered := map[string]bool{}
	panel := map[string]bool{}
	for _, route := range engine.Routes() {
		if !strings.HasPrefix(route.Path, "/api/") && !strings.HasPrefix(route.Path, "/pg/") {
			continue
		}
		key := route.Method + " " + route.Path
		registered[key] = true
		if !exempt[key] {
			panel[key] = true
		}
	}
	for _, key := range accessTokenExemptRoutes {
		assert.True(t, registered[key], "exempt route %s is no longer registered", key)
	}

	declared := map[string]int{}
	for _, key := range middleware.AccessTokenRouteRuleKeys() {
		declared[key]++
	}
	for key := range panel {
		assert.Equal(t, 1, declared[key], "panel route %s must be declared exactly once", key)
	}
	for key := range declared {
		assert.True(t, panel[key], "declared route %s is not a registered panel route", key)
	}

	permissionRoutes := map[string]authz.Permission{}
	for _, route := range channelPermissionRoutes {
		permissionRoutes[route.method+" "+joinPaths("/api/channel", route.path)] = route.permission
	}
	for _, route := range subscriptionAdminPermissionRoutes {
		permissionRoutes[route.method+" "+joinPaths("/api/subscription/admin", route.path)] = route.permission
	}
	for _, route := range redemptionPermissionRoutes {
		permissionRoutes[route.method+" "+joinPaths("/api/redemption", route.path)] = route.permission
	}
	for key, permission := range accessTokenHelperRoutes {
		permissionRoutes[key] = permission
	}
	for key, permission := range permissionRoutes {
		rule, ok := middleware.AccessTokenRouteRule(key)
		require.True(t, ok, key)
		assert.Equal(t, "scope", rule.Kind(), key)
		assert.Equal(t, service.AccessTokenScopeOf(permission), rule.Scope(), key)
	}
}

func TestDashboardPerfMetricsRequiresAdminReadAccess(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.UserAccessToken{}, &model.AuditLog{}, &model.PerfMetric{}))
	engine := gin.New()
	SetApiRouter(engine)
	for _, tc := range []struct {
		name, scope string
		role, want  int
	}{
		{"guest", "", 0, http.StatusUnauthorized},
		{"member", "log:read", common.RoleCommonUser, http.StatusForbidden},
		{"admin-profile", "profile:read", common.RoleAdminUser, http.StatusForbidden},
		{"admin-log", "log:read", common.RoleAdminUser, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/data/perf-metrics/summary", nil)
			if tc.role != 0 {
				user := model.User{Username: tc.name, AffCode: tc.name, Role: tc.role, Group: "default", Status: common.UserStatusEnabled}
				require.NoError(t, model.DB.Create(&user).Error)
				suffix, err := common.GenerateRandomCharsKey(43)
				require.NoError(t, err)
				raw := model.AccessTokenPrefix + suffix
				token := model.UserAccessToken{Name: tc.name, TokenHash: model.AccessTokenFingerprint(raw), TokenHint: model.AccessTokenHint(raw)}
				require.NoError(t, token.SetScopes([]string{tc.scope}))
				require.NoError(t, model.CreateUserAccessToken(user.Id, &token, service.AccessTokenMaxPerUser))
				req.Header.Set("Authorization", "Bearer "+raw)
			}
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, req)
			assert.Equal(t, tc.want, recorder.Code)
			assert.Contains(t, recorder.Header().Get("Cache-Control"), "no-store")
		})
	}
}

func TestAccessTokenCatalogCoversEveryPermission(t *testing.T) {
	catalog := service.AccessTokenCatalog(1, common.RoleRootUser)
	scopes := map[string]bool{}
	resources := map[string]int{}
	for _, group := range catalog {
		for _, resource := range group.Resources {
			resources[resource.Resource]++
			for _, action := range resource.Actions {
				scopes[resource.Resource+":"+action.Action] = true
			}
		}
	}
	for _, permission := range authz.AllPermissions() {
		assert.True(t, scopes[service.AccessTokenScopeOf(permission)], "root catalog lacks %s", service.AccessTokenScopeOf(permission))
	}
	for resource, count := range resources {
		assert.Equal(t, 1, count, "resource %s appears in more than one catalog entry", resource)
	}
}

func TestAccessTokenVerificationScopesAreAllListed(t *testing.T) {
	files, err := filepath.Glob("../service/*.go")
	require.NoError(t, err)
	fileSet := token.NewFileSet()
	var scopes []string
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fileSet, file, nil, 0)
		require.NoError(t, err)
		for _, declaration := range parsed.Decls {
			general, ok := declaration.(*ast.GenDecl)
			if !ok || general.Tok != token.CONST {
				continue
			}
			for _, spec := range general.Specs {
				value := spec.(*ast.ValueSpec)
				for i, name := range value.Names {
					if !strings.HasPrefix(name.Name, "VerificationScope") || i >= len(value.Values) {
						continue
					}
					literal, ok := value.Values[i].(*ast.BasicLit)
					require.True(t, ok, name.Name)
					scope, err := strconv.Unquote(literal.Value)
					require.NoError(t, err)
					scopes = append(scopes, scope)
				}
			}
		}
	}
	require.NotEmpty(t, scopes)
	for _, scope := range scopes {
		_, listed := service.AccessTokenVerificationScope(scope)
		assert.True(t, listed, "verification scope %s has no access token rule", scope)
	}
}

// setupRouterAuthzTest points the models at an empty SQLite database with the
// dashboard authentication tables and initializes authz on it as the master.
func setupRouterAuthzTest(t *testing.T) *gorm.DB {
	t.Helper()
	previousDB, previousLogDB := model.DB, model.LOG_DB
	previousMain, previousLog := common.MainDatabaseType(), common.LogDatabaseType()
	previousRedis, previousSecret, previousMaster := common.RedisEnabled, common.SessionSecret, common.IsMasterNode
	db, err := gorm.Open(sqlite.Open(t.TempDir()+"/router.db"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.UserSession{}, &model.AuditLog{}, &model.UserAccessToken{}, &model.Option{}, &model.CasbinRule{}, &model.AuthzRole{}))
	model.DB, model.LOG_DB = db, db
	common.SetDatabaseTypes(common.DatabaseTypeSQLite, common.DatabaseTypeSQLite)
	common.RedisEnabled = false
	common.SessionSecret = "router-authz-test-secret"
	common.IsMasterNode = true
	t.Cleanup(func() {
		model.DB, model.LOG_DB = previousDB, previousLogDB
		common.SetDatabaseTypes(previousMain, previousLog)
		common.RedisEnabled, common.SessionSecret, common.IsMasterNode = previousRedis, previousSecret, previousMaster
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	require.NoError(t, model.EnsureLegacyAccessTokenRetireAt(time.Now().Unix()))
	require.NoError(t, authz.Init(db))
	return db
}

// createRouterTokenUser creates an enabled user of role and a never expiring
// personal access token granting scopes.
func createRouterTokenUser(t *testing.T, db *gorm.DB, name string, role int, scopes ...string) (int, string) {
	t.Helper()
	user := &model.User{Username: name, Password: "password-placeholder", Role: role, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1, AffCode: "router-" + name}
	require.NoError(t, db.Create(user).Error)
	suffix, err := common.GenerateRandomCharsKey(43)
	require.NoError(t, err)
	raw := model.AccessTokenPrefix + suffix
	token := &model.UserAccessToken{Name: "router token", TokenHash: model.AccessTokenFingerprint(raw), TokenHint: model.AccessTokenHint(raw)}
	require.NoError(t, token.SetScopes(scopes))
	require.NoError(t, model.CreateUserAccessToken(user.Id, token, service.AccessTokenMaxPerUser))
	return user.Id, raw
}

func TestAccessTokenCatalogOmitsRechargeScopesForDeputyAdmins(t *testing.T) {
	db := setupRouterAuthzTest(t)
	const admin, deputy = 70, 71
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error { return authz.AssignDeputyInTx(tx, deputy) }))

	catalogResources := func(userID int) map[string][]string {
		resources := map[string][]string{}
		for _, group := range service.AccessTokenCatalog(userID, common.RoleAdminUser) {
			for _, resource := range group.Resources {
				for _, action := range resource.Actions {
					resources[resource.Resource] = append(resources[resource.Resource], action.Action)
				}
			}
		}
		return resources
	}
	adminResources := catalogResources(admin)
	assert.Equal(t, []string{"read", "write"}, adminResources["billing"])
	assert.Equal(t, []string{"read", "write"}, adminResources["redemption"])
	deputyResources := catalogResources(deputy)
	assert.NotContains(t, deputyResources, "billing")
	assert.NotContains(t, deputyResources, "redemption")
	assert.Equal(t, adminResources["channel"], deputyResources["channel"])
	assert.Equal(t, adminResources["user"], deputyResources["user"])

	_, err := service.NormalizeAccessTokenScopes(deputy, common.RoleAdminUser, []string{"user:read", "billing:read"})
	assert.ErrorIs(t, err, service.ErrAccessTokenScopeForbidden)
	scopes, err := service.NormalizeAccessTokenScopes(admin, common.RoleAdminUser, []string{"user:read", "billing:read"})
	require.NoError(t, err)
	assert.Equal(t, []string{"billing:read", "user:read"}, scopes)
}

// A deputy admin is refused every recharge route through the real router, also
// with a token that still carries the recharge scopes; admin and root pass.
func TestRechargeRoutesRefuseDeputyAdmins(t *testing.T) {
	db := setupRouterAuthzTest(t)
	scopes := []string{"billing:read", "billing:write", "redemption:read", "redemption:write"}
	_, rootToken := createRouterTokenUser(t, db, "recharge-root", common.RoleRootUser, scopes...)
	_, adminToken := createRouterTokenUser(t, db, "recharge-admin", common.RoleAdminUser, scopes...)
	deputyID, deputyToken := createRouterTokenUser(t, db, "recharge-deputy", common.RoleAdminUser, scopes...)
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error { return authz.AssignDeputyInTx(tx, deputyID) }))
	engine := newAccessTokenScopeTestEngine(t)

	for _, route := range rechargeRoutes {
		for _, caller := range []struct {
			name, token string
			refused     bool
		}{{"deputy", deputyToken, true}, {"admin", adminToken, false}, {"root", rootToken, false}} {
			request := httptest.NewRequest(route.method, strings.ReplaceAll(route.path, ":id", "1"), strings.NewReader("{}"))
			request.Header.Set("Authorization", "Bearer "+caller.token)
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, request)
			name := caller.name + " " + route.method + " " + route.path
			if caller.refused {
				assert.Equal(t, http.StatusForbidden, response.Code, name)
				assert.Contains(t, response.Body.String(), "Unauthorized, insufficient privileges", name)
				assert.NotContains(t, response.Body.String(), "ACCESS_TOKEN_SCOPE_DENIED", name)
				continue
			}
			// The handler ran: it answers 200, here with its own error about the
			// empty test database.
			assert.Equal(t, http.StatusOK, response.Code, name)
			assert.NotContains(t, response.Body.String(), "insufficient privileges", name)
		}
	}
}

// The session refresh route counts in a budget of its own (RF); logout, like
// sign-in, stays in the critical one (CT). Once an IP used up its critical
// budget, its page loads can still refresh the session.
func TestAuthRefreshRouteHasItsOwnRateLimit(t *testing.T) {
	previous := []any{
		common.RedisEnabled, common.GlobalApiRateLimitEnable,
		common.CriticalRateLimitEnable, common.CriticalRateLimitNum, common.CriticalRateLimitDuration,
		common.AuthRefreshRateLimitEnable, common.AuthRefreshRateLimitNum, common.AuthRefreshRateLimitDuration,
	}
	t.Cleanup(func() {
		common.RedisEnabled, common.GlobalApiRateLimitEnable = previous[0].(bool), previous[1].(bool)
		common.CriticalRateLimitEnable, common.CriticalRateLimitNum, common.CriticalRateLimitDuration = previous[2].(bool), previous[3].(int), previous[4].(int64)
		common.AuthRefreshRateLimitEnable, common.AuthRefreshRateLimitNum, common.AuthRefreshRateLimitDuration = previous[5].(bool), previous[6].(int), previous[7].(int64)
	})
	common.RedisEnabled, common.GlobalApiRateLimitEnable = false, false
	common.CriticalRateLimitEnable, common.CriticalRateLimitNum, common.CriticalRateLimitDuration = true, 2, 20*60
	common.AuthRefreshRateLimitEnable, common.AuthRefreshRateLimitNum, common.AuthRefreshRateLimitDuration = true, 3, 20*60

	// The limiters are built with the routes, so they see the values above.
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	require.NoError(t, engine.SetTrustedProxies(nil))
	SetApiRouter(engine)
	post := func(path string) int {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, path, nil)
		request.RemoteAddr = "203.0.113.91:1234"
		engine.ServeHTTP(recorder, request)
		return recorder.Code
	}

	for i := range 2 {
		assert.NotEqual(t, http.StatusTooManyRequests, post("/api/user/auth/logout"), "logout %d", i+1)
	}
	assert.Equal(t, http.StatusTooManyRequests, post("/api/user/auth/logout"), "logout uses the critical budget")
	for i := range 3 {
		assert.NotEqual(t, http.StatusTooManyRequests, post("/api/user/auth/refresh"), "refresh %d", i+1)
	}
	assert.Equal(t, http.StatusTooManyRequests, post("/api/user/auth/refresh"), "refresh has a budget of its own")
}

// PUT /api/option/model_square is root only like every /api/option route, and
// a personal access token needs option:write for it.
func TestModelSquareOptionsRouteIsRootOnly(t *testing.T) {
	db := setupRouterAuthzTest(t)
	previousOptions := common.OptionMap
	previousConfig := config.GlobalConfig.ExportAllConfigs()
	t.Cleanup(func() {
		common.OptionMap = previousOptions
		for key, value := range previousConfig {
			if operation_setting.IsModelSquareOptionKey(key) {
				operation_setting.LoadModelSquareOption(key, value)
			}
		}
	})
	common.OptionMap = map[string]string{}
	_, rootToken := createRouterTokenUser(t, db, "square-root", common.RoleRootUser, "option:write")
	_, readOnlyRootToken := createRouterTokenUser(t, db, "square-root-read", common.RoleRootUser, "option:read")
	_, adminToken := createRouterTokenUser(t, db, "square-admin", common.RoleAdminUser, "option:write")
	engine := newAccessTokenScopeTestEngine(t)
	put := func(token string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPut, "/api/option/model_square", strings.NewReader(`{"options":{"model_square_setting.show_tag_filter":true}}`))
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, request)
		return response
	}

	for _, caller := range []struct{ name, token, code string }{
		{"admin", adminToken, "AUTH_INSUFFICIENT_PRIVILEGE"},
		{"root without option:write", readOnlyRootToken, "ACCESS_TOKEN_SCOPE_DENIED"},
	} {
		response := put(caller.token)
		assert.Equal(t, http.StatusForbidden, response.Code, caller.name)
		assert.Contains(t, response.Body.String(), `"code":"`+caller.code+`"`, caller.name)
		assert.False(t, operation_setting.GetModelSquareDisplay().FilterSections.Tags, caller.name)
	}
	stored := func() map[string]string {
		var options []model.Option
		require.NoError(t, db.Find(&options).Error)
		values := make(map[string]string, len(options))
		for _, option := range options {
			values[option.Key] = option.Value
		}
		return values
	}
	assert.NotContains(t, stored(), operation_setting.ModelSquareShowTagFilterOptionKey, "a refused caller saves nothing")

	response := put(rootToken)
	assert.Equal(t, http.StatusOK, response.Code)
	assert.Contains(t, response.Body.String(), `"success":true`)
	assert.True(t, operation_setting.GetModelSquareDisplay().FilterSections.Tags)
	assert.Equal(t, "true", stored()[operation_setting.ModelSquareShowTagFilterOptionKey])
}

// useFingerprintRouterTest adds the fingerprint and system task tables to
// the router test database and turns the global API rate limit off for the
// engines built afterwards (these tests send hundreds of requests); the
// fingerprint options are restored after the test.
func useFingerprintRouterTest(t *testing.T, db *gorm.DB) {
	t.Helper()
	require.NoError(t, db.AutoMigrate(&model.SystemTask{}, &model.SystemTaskLock{},
		&model.FpMethodVersion{}, &model.FpReference{}, &model.FpBaseline{}, &model.FpProbeBatch{},
		&model.FpRun{}, &model.FpProbeResult{}, &model.FpPassiveStat{}, &model.FpModelStatus{},
		&model.FpIncident{}, &model.FpEvalResult{}, &model.FpSentinel{}, &model.FpLogEntry{},
		&model.FpLogHash{}, &model.FpCheckpoint{}, &model.FpAnchor{}, &model.FpRunner{},
		&model.FpLogState{}, &model.FpAuditAccount{}, &model.FpPassiveAlarm{}, &model.FpTokenFraming{},
		&model.FpAuditTarget{}, &model.FpRunRequest{}, &model.FpBudgetDay{}, &model.FpAdminNotice{},
		&model.FpFillerCorpus{}, &model.FpFillerItem{}, &model.FpQuickCheck{},
		&model.Token{}, &model.Channel{}, &model.Ability{}))
	previousLimit := common.GlobalApiRateLimitEnable
	common.GlobalApiRateLimitEnable = false
	saved := map[string]string{}
	for key, value := range config.GlobalConfig.ExportAllConfigs() {
		if strings.HasPrefix(key, operation_setting.FingerprintOptionKeyPrefix) {
			saved[key] = value
		}
	}
	t.Cleanup(func() {
		common.GlobalApiRateLimitEnable = previousLimit
		require.NoError(t, config.GlobalConfig.LoadFromDB(saved))
	})
}

// setFingerprintRouterOptions sets the audit switch and the public log flag.
func setFingerprintRouterOptions(t *testing.T, enabled, public bool) {
	t.Helper()
	prefix := operation_setting.FingerprintOptionKeyPrefix
	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{
		prefix + "enabled":            strconv.FormatBool(enabled),
		prefix + "public_log_enabled": strconv.FormatBool(public),
	}))
}

// createRouterLegacyRootUser creates an enabled root user with the legacy
// users.access_token raw, which skips scope checks but not session rules.
func createRouterLegacyRootUser(t *testing.T, db *gorm.DB, name, raw string) {
	t.Helper()
	user := &model.User{Username: name, Password: "password-placeholder", Role: common.RoleRootUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1, AffCode: "router-" + name, AccessToken: &raw}
	require.NoError(t, db.Create(user).Error)
}

// routerRequest sends method path (a JSON body for writes) with token, or
// anonymously when token is empty.
func routerRequest(engine *gin.Engine, method, path, token string) *httptest.ResponseRecorder {
	var request *http.Request
	if method == http.MethodGet {
		request = httptest.NewRequest(method, path, nil)
	} else {
		request = httptest.NewRequest(method, path, strings.NewReader("{}"))
		request.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, request)
	return response
}

// Every /api/fingerprints/admin route behaves as its declared rule (ds §4,
// §8): the role check runs first, so an admin gets 403 whatever its scopes;
// a scope route needs exactly its scope, ops:read or ops:write (no
// write-implies-read); and exactly the seven session routes refuse every
// access token, legacy ones included. The feature stays off, so no handler
// starts work.
func TestFingerprintAdminRoutesRequireRootAndOpsScope(t *testing.T) {
	db := setupRouterAuthzTest(t)
	useFingerprintRouterTest(t, db)
	setFingerprintRouterOptions(t, false, false)
	_, adminToken := createRouterTokenUser(t, db, "fp-admin", common.RoleAdminUser, "ops:read", "ops:write")
	_, profileToken := createRouterTokenUser(t, db, "fp-root-profile", common.RoleRootUser, "profile:read")
	scopeTokens := map[string]string{}
	_, scopeTokens["ops:read"] = createRouterTokenUser(t, db, "fp-root-read", common.RoleRootUser, "ops:read")
	_, scopeTokens["ops:write"] = createRouterTokenUser(t, db, "fp-root-write", common.RoleRootUser, "ops:write")
	_, everyScopeToken := createRouterTokenUser(t, db, "fp-root-every", common.RoleRootUser, "ops:read", "ops:write", "profile:read")
	const legacyToken = "fp-legacy-root-token-0123456789"
	createRouterLegacyRootUser(t, db, "fp-root-legacy", legacyToken)
	engine := newAccessTokenScopeTestEngine(t)

	refused := func(response *httptest.ResponseRecorder, code string) bool {
		return response.Code == http.StatusForbidden && strings.Contains(response.Body.String(), `"code":"`+code+`"`)
	}
	sessionRoutes := []string{}
	routes := 0
	for _, route := range engine.Routes() {
		if !strings.HasPrefix(route.Path, "/api/fingerprints/admin/") {
			continue
		}
		routes++
		key := route.Method + " " + route.Path
		rule, declared := middleware.AccessTokenRouteRule(key)
		require.True(t, declared, key)
		segments := strings.Split(route.Path, "/")
		for i, segment := range segments {
			if strings.HasPrefix(segment, ":") {
				segments[i] = "1"
			}
		}
		path := strings.Join(segments, "/")
		send := func(token string) *httptest.ResponseRecorder {
			return routerRequest(engine, route.Method, path, token)
		}

		response := send(adminToken)
		assert.True(t, refused(response, "AUTH_INSUFFICIENT_PRIVILEGE"), "%s admin: %d %s", key, response.Code, response.Body.String())

		switch rule.Kind() {
		case "session":
			sessionRoutes = append(sessionRoutes, key)
			for name, token := range map[string]string{"every scope": everyScopeToken, "legacy": legacyToken} {
				response = send(token)
				assert.True(t, refused(response, "AUTH_SESSION_REQUIRED"), "%s %s: %d %s", key, name, response.Code, response.Body.String())
			}
		case "scope":
			want := "ops:write"
			if route.Method == http.MethodGet {
				want = "ops:read"
			}
			require.Equal(t, want, rule.Scope(), key)
			other := map[string]string{"ops:read": "ops:write", "ops:write": "ops:read"}[want]
			for name, token := range map[string]string{"profile:read": profileToken, other: scopeTokens[other]} {
				response = send(token)
				assert.True(t, refused(response, "ACCESS_TOKEN_SCOPE_DENIED"), "%s %s: %d %s", key, name, response.Code, response.Body.String())
			}
			for name, token := range map[string]string{want: scopeTokens[want], "legacy": legacyToken} {
				response = send(token)
				assert.NotContains(t, []int{http.StatusUnauthorized, http.StatusForbidden}, response.Code, "%s %s: %s", key, name, response.Body.String())
			}
		default:
			t.Errorf("%s has rule kind %s", key, rule.Kind())
		}
	}
	assert.Equal(t, 88, routes, "15 phase-1, 52 phase-2, 20 setup and quick-check admin routes and the bulk update")
	assert.ElementsMatch(t, []string{
		"POST /api/fingerprints/admin/log/init",
		"POST /api/fingerprints/admin/log/keys",
		"POST /api/fingerprints/admin/evals/import",
		"GET /api/fingerprints/admin/batches/:batch_id/review",
		"POST /api/fingerprints/admin/batches/:batch_id/review",
		"GET /api/fingerprints/admin/fillers/:corpus_id/review",
		"POST /api/fingerprints/admin/fillers/:corpus_id/review",
	}, sessionRoutes)
}

// GET /api/fingerprints/models is root-only until audits are enabled and
// fingerprint_setting.public_status_enabled opens it to signed-in users
// (personal access tokens need profile:read); a user then sees only the
// names their groups can call, in the public shape. /api/status says
// whether the page is open.
func TestFingerprintPublicModelsRequireUserWhenEnabled(t *testing.T) {
	db := setupRouterAuthzTest(t)
	useFingerprintRouterTest(t, db)
	// InitLogDB (LOG_DB = DB) also sets the quoted column names the ability
	// queries use, which the directly opened test database skips.
	t.Setenv("LOG_SQL_DSN", "")
	require.NoError(t, model.InitLogDB())
	fingerprint.InvalidatePublicModelSummaries()
	t.Cleanup(fingerprint.InvalidatePublicModelSummaries)
	setOptions := func(enabled, open bool) {
		t.Helper()
		prefix := operation_setting.FingerprintOptionKeyPrefix
		require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{
			prefix + "enabled":               strconv.FormatBool(enabled),
			prefix + "public_status_enabled": strconv.FormatBool(open),
		}))
	}
	for _, target := range []*model.FpAuditTarget{
		{ModelKey: "[A]model-a", PublicName: "[A]model-a", BaselineModelKey: "model-a", AuditGroup: "default", Enabled: true},
		{ModelKey: "[H]model-a", PublicName: "[H]model-a", BaselineModelKey: "model-a", Enabled: true, Relay: true},
		{ModelKey: "[S]model-a", PublicName: "[S]model-a", BaselineModelKey: "model-a", AuditGroup: "hidden", Enabled: true},
		{ModelKey: "[V]model-a", PublicName: "[V]model-a", BaselineModelKey: "model-a", AuditGroup: "vip", Enabled: true},
		// Quick check only (the default audit): listed like the others.
		{ModelKey: "gpt-5.5", PublicName: "gpt-5.5", QuickCheck: true},
		// No check on: never listed.
		{ModelKey: "[O]model-a", PublicName: "[O]model-a"},
	} {
		require.NoError(t, model.CreateFpAuditTarget(target))
	}
	require.NoError(t, db.Create(&model.FpModelStatus{ModelKey: "[A]model-a", Path: model.FpPathE2E, State: "consistent", Reason: "passes_in_window",
		BaselineSource: "openrouter", BaselineId: 7, Runs7d: 3, Pass7d: 3, StateLogIndex: model.FpLogIndexNone,
		Notes: `{"indistinguishable_from":["model-a-lite"],"bank":{"kbf":{"eligible":2}},"budget":{"usd":0.5}}`}).Error)
	// The user (group default, usable groups default and vip) can call [A]
	// and [V] through their audit groups; only group hidden serves [H]. [S]
	// is audited through group hidden, so its verdict covers none of the
	// channels default sends it to.
	require.NoError(t, db.Create(&[]model.Ability{
		{Group: "default", Model: "[A]model-a", ChannelId: 1, Enabled: true},
		{Group: "hidden", Model: "[H]model-a", ChannelId: 2, Enabled: true},
		{Group: "default", Model: "[S]model-a", ChannelId: 1, Enabled: true},
		{Group: "hidden", Model: "[S]model-a", ChannelId: 2, Enabled: true},
		{Group: "vip", Model: "[V]model-a", ChannelId: 3, Enabled: true},
		{Group: "default", Model: "gpt-5.5", ChannelId: 1, Enabled: true},
		{Group: "default", Model: "[O]model-a", ChannelId: 1, Enabled: true},
	}).Error)
	_, userToken := createRouterTokenUser(t, db, "fp-models-user", common.RoleCommonUser, "profile:read")
	_, rootToken := createRouterTokenUser(t, db, "fp-models-root", common.RoleRootUser, "profile:read")
	_, opsToken := createRouterTokenUser(t, db, "fp-models-root-ops", common.RoleRootUser, "ops:read")
	engine := newAccessTokenScopeTestEngine(t)
	type answer struct {
		Code string `json:"code"`
		Data struct {
			Items []map[string]any `json:"items"`
		} `json:"data"`
	}
	get := func(path, token string) (int, answer, string) {
		t.Helper()
		response := routerRequest(engine, http.MethodGet, path, token)
		var a answer
		require.NoError(t, common.Unmarshal(response.Body.Bytes(), &a), response.Body.String())
		return response.Code, a, response.Header().Get("Cache-Control")
	}
	names := func(a answer) []string {
		var out []string
		for _, item := range a.Data.Items {
			out = append(out, item["name"].(string))
		}
		return out
	}

	for _, state := range []struct{ enabled, open bool }{{false, false}, {true, false}, {false, true}} {
		setOptions(state.enabled, state.open)
		name := fmt.Sprintf("enabled=%t open=%t", state.enabled, state.open)
		code, _, _ := get("/api/fingerprints/models", "")
		assert.Equal(t, http.StatusUnauthorized, code, name)
		code, a, _ := get("/api/fingerprints/models", userToken)
		assert.Equal(t, [2]any{http.StatusForbidden, "AUTH_INSUFFICIENT_PRIVILEGE"}, [2]any{code, a.Code}, name)
		code, a, _ = get("/api/fingerprints/models", rootToken)
		assert.ElementsMatch(t, []string{"[A]model-a", "[H]model-a", "[S]model-a", "[V]model-a", "gpt-5.5"}, names(a), name)
		assert.Equal(t, http.StatusOK, code, name)
		code, a, _ = get("/api/fingerprints/models", opsToken)
		assert.Equal(t, [2]any{http.StatusForbidden, "ACCESS_TOKEN_SCOPE_DENIED"}, [2]any{code, a.Code}, "%s: a root token needs profile:read", name)
	}

	setOptions(true, true)
	code, _, _ := get("/api/fingerprints/models", "")
	assert.Equal(t, http.StatusUnauthorized, code)
	code, a, cache := get("/api/fingerprints/models", userToken)
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "no-store, no-cache, must-revalidate, private, max-age=0", cache)
	require.ElementsMatch(t, []string{"[A]model-a", "[V]model-a", "gpt-5.5"}, names(a), "only the names the user can call through their audit group")
	i := slices.IndexFunc(a.Data.Items, func(item map[string]any) bool { return item["name"] == "[A]model-a" })
	require.GreaterOrEqual(t, i, 0)
	var keys []string
	for key := range a.Data.Items[i] {
		keys = append(keys, key)
	}
	assert.ElementsMatch(t, []string{"name", "vendor", "relay", "deep", "paused", "state", "reason", "basis", "last_checked_day", "event_day",
		"clear_passes", "audits_in_window", "passes_in_window", "window_days", "record_index", "reference_source", "indistinguishable_from",
		"live_alerts_7d", "channel_checks_7d"}, keys,
		"no model_key, notes, channel, cost, batch, baseline_id, audit_group, target id or quick_check")
	assert.Equal(t, []any{"model-a-lite"}, a.Data.Items[i]["indistinguishable_from"])
	code, a, _ = get("/api/fingerprints/models", rootToken)
	assert.Equal(t, http.StatusOK, code)
	assert.ElementsMatch(t, []string{"[A]model-a", "[H]model-a", "[S]model-a", "[V]model-a", "gpt-5.5"}, names(a))

	// /api/status: the page is open only with both switches on.
	for _, state := range []struct{ enabled, open, want bool }{{false, false, false}, {false, true, false}, {true, false, false}, {true, true, true}} {
		setOptions(state.enabled, state.open)
		response := routerRequest(engine, http.MethodGet, "/api/status", "")
		require.Equal(t, http.StatusOK, response.Code)
		var status struct {
			Data map[string]any `json:"data"`
		}
		require.NoError(t, common.Unmarshal(response.Body.Bytes(), &status))
		assert.Equal(t, state.want, status.Data["fingerprint_public_status_enabled"], "enabled=%t open=%t", state.enabled, state.open)
	}
}

// assertPublicFingerprintLogCache checks that a public log response keeps
// the shared-cache policy of its Cache-Control: one representation per
// encoding, without the private-response headers.
func assertPublicFingerprintLogCache(t *testing.T, response *httptest.ResponseRecorder, name string) {
	t.Helper()
	assert.Equal(t, []string{"Accept-Encoding"}, response.Header().Values("Vary"), name)
	for _, header := range []string{"X-Accel-Expires", "CDN-Cache-Control", "Surrogate-Control"} {
		assert.Empty(t, response.Header().Values(header), "%s %s", name, header)
	}
}

// The read-only log (dt §9.1, §13.2) is anonymous only while audits are
// enabled and the log is public, with cache headers by route and errors
// never cached; otherwise it is RootAuth with ops:read and never cached.
// fingerprintLogRateLimitRuns gives every run of the public-log rate limit
// check its own client IPs: the in-memory limiter is process-wide, so a
// repeated run (-count=2) would otherwise start already limited.
var fingerprintLogRateLimitRuns atomic.Int64

func TestFingerprintLogRoutesArePublicOnlyWhenEnabled(t *testing.T) {
	db := setupRouterAuthzTest(t)
	useFingerprintRouterTest(t, db)
	skey, _, err := note.GenerateKey(bytes.NewReader(bytes.Repeat([]byte{1}, 32)), "log.example.test/fingerprint-log")
	require.NoError(t, err)
	anchorKey, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), bytes.Repeat([]byte{0x11}, 32))
	require.NoError(t, err)
	der, err := x509.MarshalPKCS8PrivateKey(anchorKey)
	require.NoError(t, err)
	for _, name := range []string{fingerprint.EnvLogSigningKeyFile, fingerprint.EnvLogPreviousSigningKey,
		fingerprint.EnvLogPreviousSigningKeyFile, fingerprint.EnvAnchorKeyFile} {
		t.Setenv(name, "")
	}
	t.Setenv(fingerprint.EnvLogSigningKey, skey)
	t.Setenv(fingerprint.EnvAnchorKey, string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})))
	t.Setenv(fingerprint.DataKeyEnv, strings.Repeat("ab", 32))

	ctx := context.Background()
	setFingerprintRouterOptions(t, true, false)
	_, err = fingerprint.InitLog(ctx)
	require.NoError(t, err)
	_, err = fingerprint.AppendAnnotation(ctx, 0, "Synthetic annotation of the genesis entry")
	require.NoError(t, err)
	checkpoint, err := fingerprint.SignCheckpoint(ctx)
	require.NoError(t, err)
	size := checkpoint.TreeSize
	require.EqualValues(t, 2, size)
	// A pending OpenTimestamps anchor of the checkpoint: the digest with a
	// pending attestation of a synthetic calendar.
	digest := sha256.Sum256([]byte("synthetic anchored checkpoint"))
	const calendar = "https://calendar.example.test"
	stamp := append([]byte{0x00, 0x83, 0xdf, 0xe3, 0x0d, 0x2e, 0xf9, 0x0c, 0x8e, byte(len(calendar) + 1), byte(len(calendar))}, calendar...)
	receipt, err := common.Marshal(fingerprint.OTSReceipt{Calendar: calendar, TimestampB64: base64.StdEncoding.EncodeToString(stamp)})
	require.NoError(t, err)
	anchor := &model.FpAnchor{CheckpointSize: size, Kind: model.FpAnchorKindOTS, Target: calendar, Digest: hex.EncodeToString(digest[:]),
		Status: model.FpAnchorStatusPending, Receipt: model.LongText(receipt), LastError: "synthetic error", RequestBody: "synthetic body"}
	require.NoError(t, db.Create(anchor).Error)

	_, readToken := createRouterTokenUser(t, db, "fp-log-root-read", common.RoleRootUser, "ops:read")
	_, profileToken := createRouterTokenUser(t, db, "fp-log-root-profile", common.RoleRootUser, "profile:read")
	_, adminToken := createRouterTokenUser(t, db, "fp-log-admin", common.RoleAdminUser, "ops:read", "ops:write")
	engine := newAccessTokenScopeTestEngine(t)
	const jsonType = "application/json; charset=utf-8"

	for _, state := range []struct{ enabled, public bool }{{false, false}, {true, false}, {false, true}} {
		setFingerprintRouterOptions(t, state.enabled, state.public)
		name := fmt.Sprintf("enabled=%t public=%t", state.enabled, state.public)
		response := routerRequest(engine, http.MethodGet, "/api/fingerprints/log/checkpoint", "")
		assert.Equal(t, http.StatusUnauthorized, response.Code, name)
		assert.Equal(t, "private, no-store", response.Header().Get("Cache-Control"), name)
		assert.Equal(t, []string{"*"}, response.Header().Values("Vary"), name)

		response = routerRequest(engine, http.MethodGet, "/api/fingerprints/log/checkpoint", readToken)
		assert.Equal(t, http.StatusOK, response.Code, name)
		assert.Contains(t, response.Body.String(), `"success":true`, name)
		assert.Equal(t, jsonType, response.Header().Get("Content-Type"), name)
		assert.Equal(t, "private, no-store", response.Header().Get("Cache-Control"), name)
		assert.Equal(t, []string{"*"}, response.Header().Values("Vary"), name)

		response = routerRequest(engine, http.MethodGet, "/api/fingerprints/log/entries/999", readToken)
		assert.Equal(t, "private, no-store", response.Header().Get("Cache-Control"), name)
		assert.Contains(t, response.Body.String(), `"success":false`, name)

		response = routerRequest(engine, http.MethodGet, fmt.Sprintf("/api/fingerprints/log/anchors/%d/ots", anchor.Id), readToken)
		assert.Equal(t, http.StatusOK, response.Code, name)
		assert.Equal(t, "private, no-store", response.Header().Get("Cache-Control"), name)

		for caller, want := range map[string]struct{ token, code string }{
			"root without ops:read": {profileToken, "ACCESS_TOKEN_SCOPE_DENIED"},
			"admin":                 {adminToken, "AUTH_INSUFFICIENT_PRIVILEGE"},
		} {
			response = routerRequest(engine, http.MethodGet, "/api/fingerprints/log/checkpoint", want.token)
			assert.Equal(t, http.StatusForbidden, response.Code, "%s %s", name, caller)
			assert.Contains(t, response.Body.String(), `"code":"`+want.code+`"`, "%s %s", name, caller)
		}
	}

	setFingerprintRouterOptions(t, true, true)
	const immutable, short = "public, max-age=86400, immutable", "public, max-age=60"
	for _, tc := range []struct {
		path, cache string
	}{
		{"/api/fingerprints/log/checkpoint", short},
		{"/api/fingerprints/log/checkpoints?after_size=0&limit=5", short},
		{fmt.Sprintf("/api/fingerprints/log/checkpoints/%d", size), immutable},
		{fmt.Sprintf("/api/fingerprints/log/entries?from=0&to=%d", size), immutable},
		// Without to, or for an empty range, the page depends on the
		// current tree size.
		{"/api/fingerprints/log/entries?from=0", short},
		{fmt.Sprintf("/api/fingerprints/log/entries?from=%d&to=%d", size, size), short},
		{"/api/fingerprints/log/entries/0", immutable},
		{fmt.Sprintf("/api/fingerprints/log/proof/inclusion?index=0&size=%d", size), immutable},
		{fmt.Sprintf("/api/fingerprints/log/proof/consistency?old=1&new=%d", size), immutable},
		{"/api/fingerprints/log/anchors?from_size=0", short},
		{"/api/fingerprints/log/pubkeys", short},
	} {
		response := routerRequest(engine, http.MethodGet, tc.path, "")
		assert.Equal(t, http.StatusOK, response.Code, tc.path)
		assert.Contains(t, response.Body.String(), `"success":true`, tc.path)
		assert.Equal(t, jsonType, response.Header().Get("Content-Type"), tc.path)
		assert.Equal(t, tc.cache, response.Header().Get("Cache-Control"), tc.path)
		assertPublicFingerprintLogCache(t, response, tc.path)
	}
	response := routerRequest(engine, http.MethodGet, "/api/fingerprints/log/anchors?from_size=0", "")
	assert.NotContains(t, response.Body.String(), "synthetic error", "the anchors view hides last_error")
	assert.NotContains(t, response.Body.String(), "synthetic body", "the anchors view hides request_body")

	response = routerRequest(engine, http.MethodGet, fmt.Sprintf("/api/fingerprints/log/anchors/%d/ots", anchor.Id), "")
	assert.Equal(t, http.StatusOK, response.Code)
	assert.Equal(t, "application/octet-stream", response.Header().Get("Content-Type"))
	assert.Equal(t, short, response.Header().Get("Cache-Control"))
	assertPublicFingerprintLogCache(t, response, "anchor OTS file")
	assert.Equal(t, fmt.Sprintf(`attachment; filename="fp-anchor-%d.ots"`, anchor.Id), response.Header().Get("Content-Disposition"))
	assert.True(t, bytes.HasPrefix(response.Body.Bytes(), []byte("\x00OpenTimestamps\x00\x00Proof\x00")))
	assert.True(t, bytes.Contains(response.Body.Bytes(), digest[:]), "the file commits to the anchored digest")

	// Errors are never cached: an index past the tree, a missing
	// checkpoint, a parameter that is not a number, an anchor without a
	// timestamp.
	for _, path := range []string{
		fmt.Sprintf("/api/fingerprints/log/entries/%d", size),
		"/api/fingerprints/log/checkpoints/999",
		"/api/fingerprints/log/entries?from=x",
		"/api/fingerprints/log/anchors/999/ots",
	} {
		response := routerRequest(engine, http.MethodGet, path, "")
		assert.Equal(t, http.StatusOK, response.Code, path)
		assert.Contains(t, response.Body.String(), `"success":false`, path)
		assert.Equal(t, "no-store", response.Header().Get("Cache-Control"), path)
		assert.Equal(t, []string{"*"}, response.Header().Values("Vary"), path)
	}
	response = routerRequest(engine, http.MethodGet, "/api/fingerprints/log/checkpoints/999", "")
	assert.Contains(t, response.Body.String(), `"message_key":"Checkpoint {{size}} was not found"`, "a console message reaches the public as it is")

	// A failure that is not a console message (here a missing table) is
	// answered generically to the public, its text kept on the server.
	require.NoError(t, db.Migrator().DropTable(&model.FpAnchor{}))
	response = routerRequest(engine, http.MethodGet, "/api/fingerprints/log/anchors?from_size=0", "")
	assert.Equal(t, http.StatusOK, response.Code)
	assert.Contains(t, response.Body.String(), `"success":false`)
	assert.Contains(t, response.Body.String(), `"message_key":"Internal Server Error!"`)
	assert.NotContains(t, response.Body.String(), "fp_anchors")
	assert.NotContains(t, response.Body.String(), "no such table")
	assert.Equal(t, "no-store", response.Header().Get("Cache-Control"))

	// Genesis stays a root browser-session action while the log is public.
	_, rootToken := createRouterTokenUser(t, db, "fp-log-root-every", common.RoleRootUser, "ops:read", "ops:write")
	for caller, want := range map[string]struct{ token, code string }{
		"admin":    {adminToken, "AUTH_INSUFFICIENT_PRIVILEGE"},
		"root PAT": {rootToken, "AUTH_SESSION_REQUIRED"},
	} {
		response := routerRequest(engine, http.MethodPost, "/api/fingerprints/admin/log/init", want.token)
		assert.Equal(t, http.StatusForbidden, response.Code, caller)
		assert.Contains(t, response.Body.String(), `"code":"`+want.code+`"`, caller)
	}

	// While the log is public, the global API rate limit (ASVS 2.4.1)
	// counts its anonymous readers per client IP, as on every /api route:
	// the request past the limit inside the window is refused with 429
	// and is not cacheable; another client IP is still served.
	previousEnable, previousNum, previousDuration := common.GlobalApiRateLimitEnable, common.GlobalApiRateLimitNum, common.GlobalApiRateLimitDuration
	previousRedis := common.RedisEnabled
	t.Cleanup(func() {
		common.GlobalApiRateLimitEnable, common.GlobalApiRateLimitNum, common.GlobalApiRateLimitDuration = previousEnable, previousNum, previousDuration
		common.RedisEnabled = previousRedis
	})
	common.GlobalApiRateLimitEnable, common.GlobalApiRateLimitNum, common.GlobalApiRateLimitDuration = true, 3, 60
	common.RedisEnabled = false
	limited := newAccessTokenScopeTestEngine(t)
	read := func(ip string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, "/api/fingerprints/log/checkpoint", nil)
		request.RemoteAddr = "[" + ip + "]:40000"
		response := httptest.NewRecorder()
		limited.ServeHTTP(response, request)
		return response
	}
	run := fingerprintLogRateLimitRuns.Add(1)
	clientIP, otherIP := fmt.Sprintf("2001:db8:%x::7", run), fmt.Sprintf("2001:db8:%x::8", run)
	for i := range 3 {
		response := read(clientIP)
		assert.Equal(t, http.StatusOK, response.Code, "request %d", i+1)
		assert.Contains(t, response.Body.String(), `"success":true`, "request %d", i+1)
	}
	refused := read(clientIP)
	assert.Equal(t, [3]any{http.StatusTooManyRequests, "60", "no-store"},
		[3]any{refused.Code, refused.Header().Get("Retry-After"), refused.Header().Get("Cache-Control")})
	assert.Equal(t, http.StatusOK, read(otherIP).Code, "another client IP has its own count")
}
