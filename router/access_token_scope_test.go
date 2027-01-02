package router

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/QuantumNous/new-api/setting/console_setting"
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
	"GET /api/notice/popup/state",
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
	"POST /api/user/login/email/send",
	"POST /api/user/login/email/verify",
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
	"GET /api/user/epay/return",
	"POST /api/user/epay/return",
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
	"GET /api/task_plugin_options":               authz.TaskPluginBind,
	"GET /api/audit":                             authz.AuditRead,
	"GET /api/user/topup":                        authz.BillingRead,
	"POST /api/user/topup/complete":              authz.BillingWrite,
	"GET /api/user/invite_abuse/preview":         authz.BillingRead,
	"GET /api/request_plugin/instances":          authz.TaskPluginBind,
	"GET /api/option/":                           authz.OptionRead,
	"PUT /api/option/":                           authz.OptionWrite,
	"GET /api/option/client_ip":                  authz.OptionRead,
	"PATCH /api/option/model_pricing":            authz.OptionWrite,
	"POST /api/option/model_pricing/convert_all": authz.OptionWrite,
	"POST /api/option/rest_model_ratio":          authz.OptionWrite,
	"GET /api/ratio_sync/channels":               authz.OptionRead,
	"POST /api/ratio_sync/fetch":                 authz.OptionWrite,
	"PUT /api/request_plugin/instances":          authz.PluginWrite,
	"POST /api/request_plugin/dry_run":           authz.PluginWrite,
	"POST /api/system-task/log-cleanup":          authz.OpsWrite,
	"POST /api/perf-metrics/probe":               authz.ChannelOperate,
}

// delegatedPermissionTables are the route tables of the delegated areas and
// the group each one is registered under.
var delegatedPermissionTables = map[string][]permissionRoute{
	"/api/option":                optionPermissionRoutes,
	"/api/empty_refund":          emptyRefundPermissionRoutes,
	"/api/request_details":       requestDetailPermissionRoutes,
	"/api/custom-oauth-provider": customOAuthPermissionRoutes,
	"/api/performance":           performancePermissionRoutes,
	"/api/plugin/task":           taskPluginPermissionRoutes,
	"/api/system-task":           systemTaskPermissionRoutes,
	"/api/system-info":           systemInfoPermissionRoutes,
	"/api/fingerprints/admin":    fingerprintAdminPermissionRoutes,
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
	for group, routes := range delegatedPermissionTables {
		for _, route := range routes {
			permissionRoutes[route.method+" "+joinPaths(group, route.path)] = route.permission
		}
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
	sessionRoutes := []string{"POST /api/option/payment_compliance"}
	for _, route := range fingerprintAdminSessionRoutes {
		sessionRoutes = append(sessionRoutes, route.method+" "+joinPaths("/api/fingerprints/admin", route.path))
	}
	for _, key := range sessionRoutes {
		rule, ok := middleware.AccessTokenRouteRule(key)
		require.True(t, ok, key)
		assert.Equal(t, "session", rule.Kind(), key)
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

// The pricing page's one-click check takes the channel test's permission:
// guests, members, admins whose token lacks channel:operate and admins root
// took it from are refused.
func TestPerfMetricsProbeRequiresChannelOperate(t *testing.T) {
	db := setupRouterAuthzTest(t)
	require.NoError(t, db.AutoMigrate(&model.Channel{}, &model.Ability{}))
	_, memberToken := createRouterTokenUser(t, db, "probe-member", common.RoleCommonUser, "channel:operate")
	_, readerToken := createRouterTokenUser(t, db, "probe-reader", common.RoleAdminUser, "channel:read")
	revokedID, revokedToken := createRouterTokenUser(t, db, "probe-revoked", common.RoleAdminUser, "channel:operate")
	require.NoError(t, authz.SetUserPermissions(revokedID, authz.PermissionsMap{authz.ResourceChannel: {authz.ActionOperate: false}}))
	_, operatorToken := createRouterTokenUser(t, db, "probe-operator", common.RoleAdminUser, "channel:operate")
	engine := newAccessTokenScopeTestEngine(t)

	for _, tc := range []struct {
		name, token string
		want        int
	}{
		{"guest", "", http.StatusUnauthorized},
		{"member", memberToken, http.StatusForbidden},
		{"admin token without channel:operate", readerToken, http.StatusForbidden},
		{"admin without channel:operate", revokedToken, http.StatusForbidden},
		{"admin with channel:operate", operatorToken, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/perf-metrics/probe", strings.NewReader(`{"model":"router-probe-model"}`))
			req.Header.Set("Content-Type", "application/json")
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, req)
			assert.Equal(t, tc.want, recorder.Code, recorder.Body.String())
			assert.Contains(t, recorder.Header().Get("Cache-Control"), "no-store")
			if tc.want == http.StatusOK {
				// Past the permission check: the model has no channel.
				assert.Contains(t, recorder.Body.String(), `"message_key":"No enabled channel serves this model"`)
			}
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
		// The site-wide usage totals keep the scope log:read.
		assert.Equal(t, permission != authz.LogTotalsRead, scopes[service.AccessTokenScopeOf(permission)], "root catalog: %s", service.AccessTokenScopeOf(permission))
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
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.UserSession{}, &model.AuditLog{}, &model.UserAccessToken{}, &model.Option{}, &model.SystemTask{}, &model.CasbinRule{}, &model.AuthzRole{}))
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
	for _, resource := range []string{"option", "plugin", "ops", "model_audit"} {
		assert.Equal(t, []string{"read", "write"}, adminResources[resource], resource)
	}
	assert.Contains(t, adminResources["channel"], "secret_view")
	assert.NotContains(t, adminResources, "redemption")
	assert.NotContains(t, adminResources, "payment_gateway")
	deputyResources := catalogResources(deputy)
	assert.NotContains(t, deputyResources, "billing")
	assert.NotContains(t, deputyResources, "redemption")
	assert.NotContains(t, deputyResources, "payment_gateway")
	assert.Equal(t, adminResources["channel"], deputyResources["channel"])
	assert.Equal(t, adminResources["user"], deputyResources["user"])
	assert.Equal(t, adminResources["option"], deputyResources["option"])
	for _, group := range service.AccessTokenCatalog(1, common.RoleRootUser) {
		assert.NotEqual(t, "system", group.Group, "every delegated scope is a Casbin resource in the admin group")
	}

	_, err := service.NormalizeAccessTokenScopes(deputy, common.RoleAdminUser, []string{"user:read", "billing:read"})
	assert.ErrorIs(t, err, service.ErrAccessTokenScopeForbidden)
	_, err = service.NormalizeAccessTokenScopes(admin, common.RoleAdminUser, []string{"payment_gateway:read"})
	assert.ErrorIs(t, err, service.ErrAccessTokenScopeForbidden)
	_, err = service.NormalizeAccessTokenScopes(admin, common.RoleAdminUser, []string{"redemption:read"})
	assert.ErrorIs(t, err, service.ErrAccessTokenScopeForbidden)
	scopes, err := service.NormalizeAccessTokenScopes(admin, common.RoleAdminUser, []string{"user:read", "billing:read"})
	require.NoError(t, err)
	assert.Equal(t, []string{"billing:read", "user:read"}, scopes)
}

// A deputy admin is refused every recharge route through the real router, also
// with a token that still carries the recharge scopes; root passes, an admin
// passes the billing routes and, unless root granted redemption codes, is
// refused the redemption routes.
func TestRechargeRoutesRefuseDeputyAdmins(t *testing.T) {
	db := setupRouterAuthzTest(t)
	scopes := []string{"billing:read", "billing:write", "redemption:read", "redemption:write"}
	_, rootToken := createRouterTokenUser(t, db, "recharge-root", common.RoleRootUser, scopes...)
	_, adminToken := createRouterTokenUser(t, db, "recharge-admin", common.RoleAdminUser, scopes...)
	grantedID, grantedToken := createRouterTokenUser(t, db, "recharge-granted", common.RoleAdminUser, scopes...)
	require.NoError(t, authz.SetUserPermissions(grantedID, authz.PermissionsMap{authz.ResourceRedemption: {authz.ActionRead: true, authz.ActionWrite: true}}))
	deputyID, deputyToken := createRouterTokenUser(t, db, "recharge-deputy", common.RoleAdminUser, scopes...)
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error { return authz.AssignDeputyInTx(tx, deputyID) }))
	engine := newAccessTokenScopeTestEngine(t)

	// The POST routes for CDNs that block PATCH and DELETE are no way around it.
	routes := slices.Clone(rechargeRoutes)
	for group, table := range map[string][]permissionRoute{"/api/subscription/admin": subscriptionAdminPermissionRoutes, "/api/redemption": redemptionPermissionRoutes} {
		for _, route := range table {
			if route.postPath != "" {
				alias := rechargeRoutes[0]
				alias.method, alias.path, alias.permission = http.MethodPost, joinPaths(group, route.postPath), route.permission
				routes = append(routes, alias)
			}
		}
	}
	for _, route := range routes {
		redemption := route.permission.Resource == authz.ResourceRedemption
		for _, caller := range []struct {
			name, token string
			refused     bool
		}{{"deputy", deputyToken, true}, {"admin", adminToken, redemption}, {"admin granted redemption", grantedToken, false}, {"root", rootToken, false}} {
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

// The email step of a sign-in counts in a budget of its own (LE), which has room
// for every sign-in the critical budget (CT) admits from one address, with a
// replaced email address and a mistake each. A right code must not fail because
// others signed in from the same office.
func TestLoginEmailRoutesHaveTheirOwnRateLimit(t *testing.T) {
	previous := []any{common.RedisEnabled, common.GlobalApiRateLimitEnable, common.CriticalRateLimitEnable, common.CriticalRateLimitNum, common.CriticalRateLimitDuration}
	t.Cleanup(func() {
		common.RedisEnabled, common.GlobalApiRateLimitEnable = previous[0].(bool), previous[1].(bool)
		common.CriticalRateLimitEnable, common.CriticalRateLimitNum, common.CriticalRateLimitDuration = previous[2].(bool), previous[3].(int), previous[4].(int64)
	})
	common.RedisEnabled, common.GlobalApiRateLimitEnable = false, false
	common.CriticalRateLimitEnable, common.CriticalRateLimitNum, common.CriticalRateLimitDuration = true, 2, 20*60

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	require.NoError(t, engine.SetTrustedProxies(nil))
	SetApiRouter(engine)
	post := func(path string) int {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, path, nil)
		request.RemoteAddr = "203.0.113.92:1234"
		engine.ServeHTTP(recorder, request)
		return recorder.Code
	}

	for range 2 {
		post("/api/user/auth/logout")
	}
	assert.Equal(t, http.StatusTooManyRequests, post("/api/user/login"), "the first step stays in the critical budget")
	assert.Equal(t, http.StatusTooManyRequests, post("/api/user/login/verify"), "so do the other second steps")
	for signIn := range 2 {
		for _, path := range []string{"send", "verify", "send", "verify", "verify"} {
			assert.Equal(t, http.StatusOK, post("/api/user/login/email/"+path), "%s of sign-in %d", path, signIn+1)
		}
	}
	assert.Equal(t, http.StatusTooManyRequests, post("/api/user/login/email/send"))
	assert.Equal(t, http.StatusTooManyRequests, post("/api/user/login/email/verify"), "one budget for both")
}

// PUT /api/option/model_square needs option:write: admins hold it unless root
// turned it off, and a personal access token needs the option:write scope.
func TestModelSquareOptionsRouteNeedsOptionWrite(t *testing.T) {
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
	_, readOnlyRootToken := createRouterTokenUser(t, db, "square-root-read", common.RoleRootUser, "option:read")
	_, adminToken := createRouterTokenUser(t, db, "square-admin", common.RoleAdminUser, "option:write")
	deniedID, deniedToken := createRouterTokenUser(t, db, "square-admin-denied", common.RoleAdminUser, "option:write")
	require.NoError(t, authz.SetUserPermissions(deniedID, authz.PermissionsMap{authz.ResourceOption: {authz.ActionWrite: false}}))
	_, memberToken := createRouterTokenUser(t, db, "square-member", common.RoleCommonUser, "profile:read")
	engine := newAccessTokenScopeTestEngine(t)
	put := func(token string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPut, "/api/option/model_square", strings.NewReader(`{"options":{"model_square_setting.show_tag_filter":true}}`))
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, request)
		return response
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

	for _, caller := range []struct{ name, token, code string }{
		{"root without option:write", readOnlyRootToken, `"code":"ACCESS_TOKEN_SCOPE_DENIED"`},
		{"admin whose option:write root removed", deniedToken, `"message_key":"Unauthorized, insufficient privileges"`},
		{"common user", memberToken, `"code":"AUTH_INSUFFICIENT_PRIVILEGE"`},
	} {
		response := put(caller.token)
		assert.Equal(t, http.StatusForbidden, response.Code, caller.name)
		assert.Contains(t, response.Body.String(), caller.code, caller.name)
		assert.False(t, operation_setting.GetModelSquareDisplay().FilterSections.Tags, caller.name)
	}
	assert.NotContains(t, stored(), operation_setting.ModelSquareShowTagFilterOptionKey, "a refused caller saves nothing")

	response := put(adminToken)
	assert.Equal(t, http.StatusOK, response.Code)
	assert.Contains(t, response.Body.String(), `"success":true`)
	assert.True(t, operation_setting.GetModelSquareDisplay().FilterSections.Tags)
	assert.Equal(t, "true", stored()[operation_setting.ModelSquareShowTagFilterOptionKey])
}

// Publishing the System Notice as a popup and uploading its images need what
// saving an ordinary setting through PUT /api/option/ needs: option:write.
// Root, an admin and a deputy admin hold it (it is no recharge permission);
// an admin whose option:write root removed and a common user are refused,
// and an access token also needs the option:write scope. A browser session's
// answer, the refusal included, names the caller and is closed to shared
// caches, and each audit row names the operator who acted.
func TestNoticePopupPublishAndUploadNeedOptionWrite(t *testing.T) {
	db := setupRouterAuthzTest(t)
	disableGlobalAPIRateLimit(t)
	require.NoError(t, db.AutoMigrate(&model.NoticeImage{}, &model.NoticePopupAck{}, &model.SystemTask{}))
	previousOptions := common.OptionMap
	consoleSetting := console_setting.GetConsoleSetting()
	previousConsole := *consoleSetting
	t.Cleanup(func() {
		common.OptionMap = previousOptions
		*consoleSetting = previousConsole
	})
	common.OptionMap = map[string]string{}
	consoleSetting.NoticePopupEnabled, consoleSetting.NoticePopupRevision, consoleSetting.NoticePopupPublishedAt = false, 0, 0
	// A 1x1 lossless WebP.
	webp, err := base64.StdEncoding.DecodeString("UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA==")
	require.NoError(t, err)
	sum := sha256.Sum256(webp)
	imageHash := hex.EncodeToString(sum[:])

	rootID, rootReadToken := createRouterTokenUser(t, db, "notice-root", common.RoleRootUser, "option:read")
	adminID, adminToken := createRouterTokenUser(t, db, "notice-admin", common.RoleAdminUser, "option:write")
	_, adminReadToken := createRouterTokenUser(t, db, "notice-admin-read", common.RoleAdminUser, "option:read")
	deputyID, _ := createRouterTokenUser(t, db, "notice-deputy", common.RoleAdminUser, "option:write")
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error { return authz.AssignDeputyInTx(tx, deputyID) }))
	deniedID, deniedToken := createRouterTokenUser(t, db, "notice-denied", common.RoleAdminUser, "option:write")
	require.NoError(t, authz.SetUserPermissions(deniedID, authz.PermissionsMap{authz.ResourceOption: {authz.ActionWrite: false}}))
	memberID, _ := createRouterTokenUser(t, db, "notice-member", common.RoleCommonUser, "profile:read")
	engine := newAccessTokenScopeTestEngine(t)

	routes := []struct {
		path, action string
		body         func(caller string) []byte
	}{
		{"/api/option/notice/popup", "notice_popup.publish", func(caller string) []byte {
			return []byte(`{"notice":"Notice published by ` + caller + `"}`)
		}},
		{"/api/option/notice/image", "notice_popup.image_upload", func(string) []byte { return webp }},
	}
	send := func(path string, body []byte, credential string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+credential)
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, request)
		return response
	}
	auditOperators := func(action string) []int {
		var operators []int
		require.NoError(t, db.Model(&model.AuditLog{}).Where("action = ?", action).Order("id").Pluck("user_id", &operators).Error)
		return operators
	}
	var storedImages int64

	refusals := []struct {
		name, credential, body string
		echoed                 int
	}{
		{"admin session whose option:write root removed", routerSessionTokenFor(t, deniedID), `"message_key":"Unauthorized, insufficient privileges"`, deniedID},
		{"admin token whose option:write root removed", deniedToken, `"message_key":"Unauthorized, insufficient privileges"`, 0},
		{"common user session", routerSessionTokenFor(t, memberID), `"code":"AUTH_INSUFFICIENT_PRIVILEGE"`, 0},
		{"root token without option:write", rootReadToken, `"code":"ACCESS_TOKEN_SCOPE_DENIED"`, 0},
		{"admin token without option:write", adminReadToken, `"code":"ACCESS_TOKEN_SCOPE_DENIED"`, 0},
	}
	for _, route := range routes {
		for _, caller := range refusals {
			name := route.path + " " + caller.name
			response := send(route.path, route.body(caller.name), caller.credential)
			assert.Equal(t, http.StatusForbidden, response.Code, name)
			assert.Contains(t, response.Body.String(), caller.body, name)
			assertNoSharedCache(t, response, name)
			if caller.echoed != 0 {
				assert.Equal(t, []string{strconv.Itoa(caller.echoed)}, response.Header().Values(middleware.AuthUserIDHeader), name)
			}
		}
		assert.Empty(t, auditOperators(route.action), "a refused %s writes no %s row", route.path, route.action)
	}
	assert.NotContains(t, common.OptionMap, "Notice", "a refused caller publishes nothing")
	require.NoError(t, db.Model(&model.NoticeImage{}).Count(&storedImages).Error)
	assert.Zero(t, storedImages, "a refused caller stores no image")

	allowed := []struct {
		name, credential string
		operator         int
		session          bool
	}{
		{"root session", routerSessionTokenFor(t, rootID), rootID, true},
		{"admin session", routerSessionTokenFor(t, adminID), adminID, true},
		{"deputy admin session", routerSessionTokenFor(t, deputyID), deputyID, true},
		{"admin token with option:write", adminToken, adminID, false},
	}
	for _, route := range routes {
		var operators []int
		for _, caller := range allowed {
			name := route.path + " " + caller.name
			response := send(route.path, route.body(caller.name), caller.credential)
			require.Equal(t, http.StatusOK, response.Code, "%s: %s", name, response.Body.String())
			assert.Contains(t, response.Body.String(), `"success":true`, name)
			assertNoSharedCache(t, response, name)
			if caller.session {
				assert.Equal(t, []string{strconv.Itoa(caller.operator)}, response.Header().Values(middleware.AuthUserIDHeader), name)
			}
			if route.action == "notice_popup.publish" {
				assert.Equal(t, "Notice published by "+caller.name, common.OptionMap["Notice"], name)
				assert.True(t, consoleSetting.NoticePopupEnabled, name)
			} else {
				assert.Contains(t, response.Body.String(), `"url":"/api/notice/image/`+imageHash+`.webp"`, name)
			}
			operators = append(operators, caller.operator)
		}
		assert.Equal(t, operators, auditOperators(route.action), "each %s row names its operator", route.action)
	}
	require.NoError(t, db.Model(&model.NoticeImage{}).Count(&storedImages).Error)
	assert.Equal(t, int64(1), storedImages, "the same bytes are one stored image")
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
// §8): an admin holding model_audit passes like root, an admin whose
// model_audit root removed and a common user are refused; a scope route
// needs exactly its scope, model_audit:read or model_audit:write (no
// write-implies-read, and the old ops scopes no longer open it); and exactly
// the seven session routes refuse every access token, legacy ones included,
// while an admin browser session passes them. The feature stays off, so no
// handler starts work.
func TestFingerprintAdminRoutesRequireModelAuditScope(t *testing.T) {
	db := setupRouterAuthzTest(t)
	useFingerprintRouterTest(t, db)
	setFingerprintRouterOptions(t, false, false)
	modelAudit := []string{"model_audit:read", "model_audit:write"}
	adminID, adminToken := createRouterTokenUser(t, db, "fp-admin", common.RoleAdminUser, modelAudit...)
	// The passive statistics count the requests of users, for log_totals:read.
	require.NoError(t, authz.SetUserPermissions(adminID, authz.PermissionsMap{authz.ResourceLogTotals: {authz.ActionRead: true}}))
	deniedID, deniedToken := createRouterTokenUser(t, db, "fp-admin-denied", common.RoleAdminUser, modelAudit...)
	require.NoError(t, authz.SetUserPermissions(deniedID, authz.PermissionsMap{authz.ResourceModelAudit: {authz.ActionRead: false, authz.ActionWrite: false}}))
	_, memberToken := createRouterTokenUser(t, db, "fp-member", common.RoleCommonUser, "profile:read")
	_, profileToken := createRouterTokenUser(t, db, "fp-root-profile", common.RoleRootUser, "profile:read")
	_, opsToken := createRouterTokenUser(t, db, "fp-root-ops", common.RoleRootUser, "ops:read", "ops:write")
	scopeTokens := map[string]string{}
	_, scopeTokens["model_audit:read"] = createRouterTokenUser(t, db, "fp-root-read", common.RoleRootUser, "model_audit:read")
	_, scopeTokens["model_audit:write"] = createRouterTokenUser(t, db, "fp-root-write", common.RoleRootUser, "model_audit:write")
	_, everyScopeToken := createRouterTokenUser(t, db, "fp-root-every", common.RoleRootUser, "model_audit:read", "model_audit:write", "profile:read")
	const legacyToken = "fp-legacy-root-token-0123456789"
	createRouterLegacyRootUser(t, db, "fp-root-legacy", legacyToken)
	adminSession := routerSessionToken(t, db, "fp-admin-session", common.RoleAdminUser)
	engine := newAccessTokenScopeTestEngine(t)

	refused := func(response *httptest.ResponseRecorder, marker string) bool {
		return response.Code == http.StatusForbidden && strings.Contains(response.Body.String(), marker)
	}
	const casbinRefusal = `"message_key":"Unauthorized, insufficient privileges"`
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

		response := send(memberToken)
		assert.True(t, refused(response, `"code":"AUTH_INSUFFICIENT_PRIVILEGE"`), "%s member: %d %s", key, response.Code, response.Body.String())

		switch rule.Kind() {
		case "session":
			sessionRoutes = append(sessionRoutes, key)
			for name, token := range map[string]string{"every scope": everyScopeToken, "legacy": legacyToken, "admin": adminToken} {
				response = send(token)
				assert.True(t, refused(response, `"code":"AUTH_SESSION_REQUIRED"`), "%s %s: %d %s", key, name, response.Code, response.Body.String())
			}
			response = send(adminSession)
			assert.NotContains(t, []int{http.StatusUnauthorized, http.StatusForbidden}, response.Code, "%s admin session: %s", key, response.Body.String())
		case "scope":
			want := "model_audit:write"
			if route.Method == http.MethodGet {
				want = "model_audit:read"
			}
			require.Equal(t, want, rule.Scope(), key)
			other := map[string]string{"model_audit:read": "model_audit:write", "model_audit:write": "model_audit:read"}[want]
			for name, token := range map[string]string{"profile:read": profileToken, other: scopeTokens[other], "ops:*": opsToken} {
				response = send(token)
				assert.True(t, refused(response, `"code":"ACCESS_TOKEN_SCOPE_DENIED"`), "%s %s: %d %s", key, name, response.Code, response.Body.String())
			}
			response = send(deniedToken)
			assert.True(t, refused(response, casbinRefusal), "%s admin without model_audit: %d %s", key, response.Code, response.Body.String())
			for name, token := range map[string]string{want: scopeTokens[want], "legacy": legacyToken, "admin": adminToken} {
				response = send(token)
				assert.NotContains(t, []int{http.StatusUnauthorized, http.StatusForbidden}, response.Code, "%s %s: %s", key, name, response.Body.String())
			}
		default:
			t.Errorf("%s has rule kind %s", key, rule.Kind())
		}
	}
	assert.Equal(t, 92, routes, "15 phase-1, 52 phase-2, 20 setup and quick-check admin routes, the bulk update and the POST routes of the 4 deletions")
	assert.ElementsMatch(t, []string{
		"POST /api/fingerprints/admin/log/init",
		"POST /api/fingerprints/admin/log/keys",
		"POST /api/fingerprints/admin/evals/import",
		"GET /api/fingerprints/admin/batches/:batch_id/review",
		"POST /api/fingerprints/admin/batches/:batch_id/review",
		"GET /api/fingerprints/admin/fillers/:corpus_id/review",
		"POST /api/fingerprints/admin/fillers/:corpus_id/review",
	}, sessionRoutes)
	deniedSession := routerSessionTokenFor(t, deniedID)
	response := routerRequest(engine, http.MethodPost, "/api/fingerprints/admin/log/init", deniedSession)
	assert.True(t, refused(response, casbinRefusal), "a session route still needs model_audit: %d %s", response.Code, response.Body.String())
}

// routerSessionToken creates an enabled user of role and returns a dashboard
// login access token for it.
func routerSessionToken(t *testing.T, db *gorm.DB, name string, role int) string {
	t.Helper()
	user := &model.User{Username: name, Password: "password-placeholder", Role: role, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1, AffCode: "router-" + name}
	require.NoError(t, db.Create(user).Error)
	return routerSessionTokenFor(t, user.Id)
}

// routerSessionTokenFor returns a dashboard login access token for userID.
func routerSessionTokenFor(t *testing.T, userID int) string {
	t.Helper()
	bundle, err := service.CreateLoginSession(userID, "password", "127.0.0.1", "router-test")
	require.NoError(t, err)
	return bundle.AccessToken
}

// GET /api/fingerprints/models is for admins holding model_audit:read until
// audits are enabled and fingerprint_setting.public_status_enabled opens it to
// signed-in users (personal access tokens need profile:read); a user then
// sees only the names their groups can call, in the public shape, while a
// model audit reader sees every name. /api/status says whether the page is
// open.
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
	_, adminToken := createRouterTokenUser(t, db, "fp-models-admin", common.RoleAdminUser, "profile:read")
	deniedID, deniedToken := createRouterTokenUser(t, db, "fp-models-admin-denied", common.RoleAdminUser, "profile:read")
	require.NoError(t, authz.SetUserPermissions(deniedID, authz.PermissionsMap{authz.ResourceModelAudit: {authz.ActionRead: false}}))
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
		code, a, _ = get("/api/fingerprints/models", adminToken)
		assert.Equal(t, http.StatusOK, code, name)
		assert.ElementsMatch(t, []string{"[A]model-a", "[H]model-a", "[S]model-a", "[V]model-a", "gpt-5.5"}, names(a), name)
		code, _, _ = get("/api/fingerprints/models", deniedToken)
		assert.Equal(t, http.StatusForbidden, code, "%s: an admin without model_audit:read", name)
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
	code, a, _ = get("/api/fingerprints/models", adminToken)
	assert.Equal(t, http.StatusOK, code)
	assert.ElementsMatch(t, []string{"[A]model-a", "[H]model-a", "[S]model-a", "[V]model-a", "gpt-5.5"}, names(a), "a model audit reader sees every name")
	code, a, _ = get("/api/fingerprints/models", deniedToken)
	assert.Equal(t, http.StatusOK, code)
	assert.ElementsMatch(t, []string{"[A]model-a", "[V]model-a", "gpt-5.5"}, names(a), "without model_audit:read an admin sees what a user sees")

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
// never cached; otherwise it needs an admin holding model_audit:read (a token
// needs that scope) and is never cached.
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

	_, readToken := createRouterTokenUser(t, db, "fp-log-root-read", common.RoleRootUser, "model_audit:read")
	_, profileToken := createRouterTokenUser(t, db, "fp-log-root-profile", common.RoleRootUser, "profile:read")
	_, opsToken := createRouterTokenUser(t, db, "fp-log-root-ops", common.RoleRootUser, "ops:read")
	_, adminToken := createRouterTokenUser(t, db, "fp-log-admin", common.RoleAdminUser, "model_audit:read", "model_audit:write")
	deniedID, deniedToken := createRouterTokenUser(t, db, "fp-log-admin-denied", common.RoleAdminUser, "model_audit:read")
	require.NoError(t, authz.SetUserPermissions(deniedID, authz.PermissionsMap{authz.ResourceModelAudit: {authz.ActionRead: false}}))
	_, memberToken := createRouterTokenUser(t, db, "fp-log-member", common.RoleCommonUser, "profile:read")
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

		response = routerRequest(engine, http.MethodGet, "/api/fingerprints/log/checkpoint", adminToken)
		assert.Equal(t, http.StatusOK, response.Code, "%s admin", name)
		assert.Equal(t, "private, no-store", response.Header().Get("Cache-Control"), name)
		for caller, want := range map[string]struct{ token, marker string }{
			"root without model_audit:read": {profileToken, `"code":"ACCESS_TOKEN_SCOPE_DENIED"`},
			"root with ops:read only":       {opsToken, `"code":"ACCESS_TOKEN_SCOPE_DENIED"`},
			"admin without model_audit":     {deniedToken, `"message_key":"Unauthorized, insufficient privileges"`},
			"common user":                   {memberToken, `"code":"AUTH_INSUFFICIENT_PRIVILEGE"`},
		} {
			response = routerRequest(engine, http.MethodGet, "/api/fingerprints/log/checkpoint", want.token)
			assert.Equal(t, http.StatusForbidden, response.Code, "%s %s", name, caller)
			assert.Contains(t, response.Body.String(), want.marker, "%s %s", name, caller)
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

	// Genesis stays a browser-session action while the log is public.
	_, rootToken := createRouterTokenUser(t, db, "fp-log-root-every", common.RoleRootUser, "model_audit:read", "model_audit:write")
	for caller, want := range map[string]struct{ token, code string }{
		"common user": {memberToken, "AUTH_INSUFFICIENT_PRIVILEGE"},
		"admin PAT":   {adminToken, "AUTH_SESSION_REQUIRED"},
		"root PAT":    {rootToken, "AUTH_SESSION_REQUIRED"},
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

// The routes that were root only now follow their permission: an admin holds
// it by default, root can turn it off per admin, a deputy keeps it (none of
// them is a recharge permission) and a common user never reaches them.
func TestDelegatedAdminRoutesFollowTheirPermission(t *testing.T) {
	db := setupRouterAuthzTest(t)
	useFingerprintRouterTest(t, db)
	setFingerprintRouterOptions(t, false, false)
	require.NoError(t, db.AutoMigrate(&model.CustomOAuthProvider{}, &model.SystemInstance{}))
	previousOptions := common.OptionMap
	t.Cleanup(func() { common.OptionMap = previousOptions })
	common.OptionMap = map[string]string{"SystemName": common.SystemName}
	previousName := common.SystemName
	t.Cleanup(func() { common.SystemName = previousName })
	engine := newAccessTokenScopeTestEngine(t)

	for _, tc := range []struct {
		method, path, body string
		permission         authz.Permission
	}{
		{http.MethodGet, "/api/option/", "", authz.OptionRead},
		{http.MethodPut, "/api/option/", `{"key":"SystemName","value":"Delegated"}`, authz.OptionWrite},
		{http.MethodGet, "/api/custom-oauth-provider/", "", authz.OptionRead},
		{http.MethodGet, "/api/performance/stats", "", authz.OpsRead},
		{http.MethodGet, "/api/ratio_sync/channels", "", authz.OptionRead},
		{http.MethodGet, "/api/plugin/task", "", authz.PluginRead},
		{http.MethodGet, "/api/system-task/list", "", authz.OpsRead},
		{http.MethodGet, "/api/system-info/instances", "", authz.OpsRead},
		{http.MethodGet, "/api/fingerprints/admin/status", "", authz.ModelAuditRead},
	} {
		name := tc.method + " " + tc.path
		scope := service.AccessTokenScopeOf(tc.permission)
		suffix := strings.NewReplacer("/", "-", ":", "-").Replace(name)
		adminID, adminToken := createRouterTokenUser(t, db, "admin"+suffix, common.RoleAdminUser, scope)
		deniedID, deniedToken := createRouterTokenUser(t, db, "denied"+suffix, common.RoleAdminUser, scope)
		require.NoError(t, authz.SetUserPermissions(deniedID, authz.PermissionsMap{tc.permission.Resource: {tc.permission.Action: false}}))
		deputyID, deputyToken := createRouterTokenUser(t, db, "deputy"+suffix, common.RoleAdminUser, scope)
		require.NoError(t, db.Transaction(func(tx *gorm.DB) error { return authz.AssignDeputyInTx(tx, deputyID) }))
		_, memberToken := createRouterTokenUser(t, db, "member"+suffix, common.RoleCommonUser, "profile:read")
		send := func(token string) *httptest.ResponseRecorder {
			request := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Authorization", "Bearer "+token)
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, request)
			return response
		}
		for caller, token := range map[string]string{"admin": adminToken, "deputy": deputyToken} {
			response := send(token)
			assert.NotContains(t, []int{http.StatusUnauthorized, http.StatusForbidden}, response.Code, "%s %s: %s", name, caller, response.Body.String())
		}
		response := send(deniedToken)
		assert.Equal(t, http.StatusForbidden, response.Code, name)
		assert.Contains(t, response.Body.String(), "Unauthorized, insufficient privileges", name)
		response = send(memberToken)
		assert.Equal(t, http.StatusForbidden, response.Code, name)
		assert.Contains(t, response.Body.String(), `"code":"AUTH_INSUFFICIENT_PRIVILEGE"`, name)

		// A browser session: every answer, the permission refusal included,
		// names the signed-in caller and is closed to shared caches, so the
		// console can refuse a response an intermediary replays. The refused
		// admin also lacks plugins and model audit, which the settings routes
		// accept as well.
		refusedID, _ := createRouterTokenUser(t, db, "refused"+suffix, common.RoleAdminUser, scope)
		require.NoError(t, authz.SetUserPermissions(refusedID, authz.PermissionsMap{
			tc.permission.Resource:   {tc.permission.Action: false},
			authz.ResourcePlugin:     {tc.permission.Action: false},
			authz.ResourceModelAudit: {tc.permission.Action: false},
		}))
		for caller, session := range map[string]struct {
			userID  int
			allowed bool
		}{"admin session": {adminID, true}, "refused admin session": {refusedID, false}} {
			response = send(routerSessionTokenFor(t, session.userID))
			if session.allowed {
				assert.NotContains(t, []int{http.StatusUnauthorized, http.StatusForbidden}, response.Code, "%s %s: %s", name, caller, response.Body.String())
			} else {
				assert.Equal(t, http.StatusForbidden, response.Code, "%s %s", name, caller)
			}
			assert.Equal(t, []string{strconv.Itoa(session.userID)}, response.Header().Values(middleware.AuthUserIDHeader), "%s %s", name, caller)
			assertNoSharedCache(t, response, name+" "+caller)
		}
	}
}

// Pricing writes and log cleanup also need billing:write: a deputy admin
// holds option:write and ops:write but is refused them, an admin is not; a
// token of that admin needs the billing:write scope as well.
func TestPricingWritesAndLogCleanupNeedBillingWrite(t *testing.T) {
	db := setupRouterAuthzTest(t)
	useFingerprintRouterTest(t, db)
	require.NoError(t, db.AutoMigrate(&model.Log{}))
	engine := newAccessTokenScopeTestEngine(t)
	scopes := []string{"option:write", "ops:write", "billing:write"}
	_, adminToken := createRouterTokenUser(t, db, "billing-admin", common.RoleAdminUser, scopes...)
	_, unscopedToken := createRouterTokenUser(t, db, "billing-admin-unscoped", common.RoleAdminUser, "option:write", "ops:write")
	deputyID, deputyToken := createRouterTokenUser(t, db, "billing-deputy", common.RoleAdminUser, scopes...)
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error { return authz.AssignDeputyInTx(tx, deputyID) }))
	for _, route := range []struct{ method, path string }{
		{http.MethodPatch, "/api/option/model_pricing"},
		{http.MethodPost, "/api/option/model_pricing"},
		{http.MethodPost, "/api/option/model_pricing/convert_all"},
		{http.MethodPost, "/api/option/rest_model_ratio"},
		{http.MethodPost, "/api/system-task/log-cleanup"},
	} {
		name := route.method + " " + route.path
		response := routerRequest(engine, route.method, route.path, deputyToken)
		assert.Equal(t, http.StatusForbidden, response.Code, name)
		assert.Contains(t, response.Body.String(), "Unauthorized, insufficient privileges", name)
		response = routerRequest(engine, route.method, route.path, unscopedToken)
		assert.Equal(t, http.StatusForbidden, response.Code, name)
		assert.Contains(t, response.Body.String(), `"code":"ACCESS_TOKEN_SCOPE_DENIED"`, name)
		if route.path == "/api/option/rest_model_ratio" {
			continue // the handler would reset the process-wide ratios
		}
		response = routerRequest(engine, route.method, route.path, adminToken)
		assert.NotEqual(t, http.StatusForbidden, response.Code, "%s admin: %s", name, response.Body.String())
	}
}

// A personal access token acts only within its scopes on the settings API
// too: a key whose area has its own permission (payment gateway, model
// audit, plugins, billing) needs that scope besides option:read/write, as
// the area's dedicated routes do, so a settings token cannot reach the
// payment gateway keys. Browser sessions and legacy tokens carry the owner's
// whole grant.
func TestOptionKeyAreasFollowAccessTokenScopes(t *testing.T) {
	db := setupRouterAuthzTest(t)
	previousOptions := common.OptionMap
	model.InitOptionMap()
	common.OptionMapRWMutex.RLock()
	defaults := maps.Clone(common.OptionMap)
	common.OptionMapRWMutex.RUnlock()
	t.Cleanup(func() {
		for key, value := range defaults {
			if common.OptionMap[key] != value {
				assert.NoError(t, model.UpdateOption(key, value), key)
			}
		}
		common.OptionMap = previousOptions
	})
	engine := newAccessTokenScopeTestEngine(t)
	settingsScopes := []string{"option:read", "option:write"}
	_, settingsToken := createRouterTokenUser(t, db, "settings-root", common.RoleRootUser, settingsScopes...)
	_, gatewayToken := createRouterTokenUser(t, db, "gateway-settings-root", common.RoleRootUser,
		append(slices.Clone(settingsScopes), "payment_gateway:read", "payment_gateway:write", "model_audit:read", "model_audit:write", "plugin:read", "plugin:write", "billing:write")...)
	const legacyRaw = "router-legacy-settings-token-0123456789"
	createRouterLegacyRootUser(t, db, "legacy-settings-root", legacyRaw)
	send := func(method, body, token string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, "/api/option/", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, request)
		return response
	}
	listed := func(token string) map[string]string {
		response := send(http.MethodGet, "", token)
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		var body struct {
			Data []model.Option `json:"data"`
		}
		require.NoError(t, common.Unmarshal(response.Body.Bytes(), &body))
		keys := make(map[string]string, len(body.Data))
		for _, option := range body.Data {
			keys[option.Key] = option.Value
		}
		return keys
	}

	settings := listed(settingsToken)
	assert.Contains(t, settings, "SystemName")
	for _, key := range []string{"PayAddress", "EpayId", "WaffoMerchantId", "fingerprint_setting.enabled", "TaskPluginEnabled"} {
		assert.NotContains(t, settings, key)
		assert.Contains(t, listed(gatewayToken), key)
		assert.Contains(t, listed(legacyRaw), key)
	}
	for _, tc := range []struct{ key, value string }{
		{"PayAddress", "https://attacker.example/pay"},
		{"StripeApiSecret", "sk_attacker"},
		{"EpayKey", "attacker-key"},
		{"fingerprint_setting.enabled", "true"},
		{"TaskPluginEnabled", "false"},
		{"QuotaForNewUser", "500"},
	} {
		body := fmt.Sprintf(`{"key":%q,"value":%q}`, tc.key, tc.value)
		response := send(http.MethodPut, body, settingsToken)
		assert.Equal(t, http.StatusForbidden, response.Code, tc.key)
		assert.Contains(t, response.Body.String(), "Unauthorized, insufficient privileges", tc.key)
		assert.Equal(t, defaults[tc.key], common.OptionMap[tc.key], "%s is unchanged", tc.key)
		response = send(http.MethodPut, body, gatewayToken)
		assert.Equal(t, http.StatusOK, response.Code, "%s: %s", tc.key, response.Body.String())
		assert.Contains(t, response.Body.String(), `"success":true`, tc.key)
	}
	response := send(http.MethodPut, `{"key":"SystemName","value":"Scripted Site"}`, settingsToken)
	assert.Contains(t, response.Body.String(), `"success":true`)
	response = send(http.MethodPut, `{"key":"PayAddress","value":"https://pay.example/legacy"}`, legacyRaw)
	assert.Contains(t, response.Body.String(), `"success":true`, "a legacy token keeps its owner's grant")

	// A second permission on a route needs its scope as well.
	response = routerRequest(engine, http.MethodPatch, "/api/option/model_pricing", settingsToken)
	assert.Equal(t, http.StatusForbidden, response.Code)
	assert.Contains(t, response.Body.String(), `"code":"ACCESS_TOKEN_SCOPE_DENIED"`)
	assert.Contains(t, response.Body.String(), "billing:write")
}

// The Plugins and Model audit pages keep their own settings as option keys:
// GET and PUT /api/option/ take option, plugin or model_audit, and an admin
// root left on Plugins and Model audit but took off System settings reads
// and writes only those keys (the matrix says these areas include their
// settings). Without any of the three the routes are refused.
func TestOptionRoutesServePluginAndModelAuditSettings(t *testing.T) {
	db := setupRouterAuthzTest(t)
	previousOptions := common.OptionMap
	model.InitOptionMap()
	common.OptionMapRWMutex.RLock()
	defaults := maps.Clone(common.OptionMap)
	common.OptionMapRWMutex.RUnlock()
	t.Cleanup(func() {
		for key, value := range defaults {
			if common.OptionMap[key] != value {
				assert.NoError(t, model.UpdateOption(key, value), key)
			}
		}
		common.OptionMap = previousOptions
	})
	engine := newAccessTokenScopeTestEngine(t)
	settingsOff := authz.PermissionsMap{authz.ResourceOption: {authz.ActionRead: false, authz.ActionWrite: false}}
	adminSession := routerSessionToken(t, db, "plugins-and-audit-admin", common.RoleAdminUser)
	var adminID int
	require.NoError(t, db.Model(&model.User{}).Where("username = ?", "plugins-and-audit-admin").Select("id").Scan(&adminID).Error)
	require.NoError(t, authz.SetUserPermissions(adminID, settingsOff))
	noneSession := routerSessionToken(t, db, "no-settings-admin", common.RoleAdminUser)
	var noneID int
	require.NoError(t, db.Model(&model.User{}).Where("username = ?", "no-settings-admin").Select("id").Scan(&noneID).Error)
	require.NoError(t, authz.SetUserPermissions(noneID, settingsOff))
	require.NoError(t, authz.SetUserPermissions(noneID, authz.PermissionsMap{
		authz.ResourcePlugin:     {authz.ActionRead: false, authz.ActionWrite: false},
		authz.ResourceModelAudit: {authz.ActionRead: false, authz.ActionWrite: false},
	}))
	send := func(method, body, token string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, "/api/option/", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, request)
		return response
	}

	response := send(http.MethodGet, "", adminSession)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var listed struct {
		Data []model.Option `json:"data"`
	}
	require.NoError(t, common.Unmarshal(response.Body.Bytes(), &listed))
	keys := make([]string, 0, len(listed.Data))
	for _, option := range listed.Data {
		keys = append(keys, option.Key)
	}
	assert.Contains(t, keys, "TaskPluginEnabled")
	assert.Contains(t, keys, "fingerprint_setting.enabled")
	for _, key := range []string{"SystemName", "SMTPServer", "QuotaForNewUser", "PayAddress", "ResendKeyConfigured", "CompletionRatioMeta"} {
		assert.NotContains(t, keys, key, "%s needs System settings", key)
	}
	for _, key := range keys {
		assert.True(t, key == "TaskPluginEnabled" || strings.HasPrefix(key, "TaskPlugin") || strings.HasPrefix(key, "fingerprint_setting.") ||
			strings.HasPrefix(key, "request_plugin_setting."), "an admin without System settings sees %s", key)
	}
	for _, tc := range []struct{ key, value string }{
		{"TaskPluginEnabled", defaults["TaskPluginEnabled"]},
		{"fingerprint_setting.public_status_enabled", "true"},
	} {
		response = send(http.MethodPut, fmt.Sprintf(`{"key":%q,"value":%q}`, tc.key, tc.value), adminSession)
		assert.Equal(t, http.StatusOK, response.Code, "%s: %s", tc.key, response.Body.String())
		assert.Contains(t, response.Body.String(), `"success":true`, tc.key)
	}
	response = send(http.MethodPut, `{"key":"SystemName","value":"Not Allowed"}`, adminSession)
	assert.Equal(t, http.StatusForbidden, response.Code)
	assert.Equal(t, defaults["SystemName"], common.OptionMap["SystemName"])

	for _, method := range []string{http.MethodGet, http.MethodPut} {
		response = send(method, `{"key":"TaskPluginEnabled","value":"true"}`, noneSession)
		assert.Equal(t, http.StatusForbidden, response.Code, method)
		assert.Contains(t, response.Body.String(), "Unauthorized, insufficient privileges", method)
	}
}

// The payment gateway routes are root only by default: an admin is refused
// unless root granted payment_gateway, a deputy always.
func TestPaymentGatewayRoutesRefuseAdmins(t *testing.T) {
	db := setupRouterAuthzTest(t)
	engine := newAccessTokenScopeTestEngine(t)
	scopes := []string{"payment_gateway:read", "payment_gateway:write"}
	_, rootToken := createRouterTokenUser(t, db, "gateway-root", common.RoleRootUser, scopes...)
	_, adminToken := createRouterTokenUser(t, db, "gateway-admin", common.RoleAdminUser, scopes...)
	grantedID, grantedToken := createRouterTokenUser(t, db, "gateway-granted", common.RoleAdminUser, scopes...)
	require.NoError(t, authz.SetUserPermissions(grantedID, authz.PermissionsMap{authz.ResourcePaymentGateway: {authz.ActionRead: true, authz.ActionWrite: true}}))
	deputyID, deputyToken := createRouterTokenUser(t, db, "gateway-deputy", common.RoleAdminUser, scopes...)
	require.NoError(t, db.Create(&model.CasbinRule{Ptype: "p", V0: authz.UserSubject(deputyID), V1: authz.ResourcePaymentGateway, V2: authz.ActionRead, V3: authz.EffectAllow}).Error)
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error { return authz.AssignDeputyInTx(tx, deputyID) }))
	require.NoError(t, authz.ReloadPolicy())
	adminSession := routerSessionTokenFor(t, grantedID)
	plainAdminSession := routerSessionToken(t, db, "gateway-admin-session", common.RoleAdminUser)

	for _, route := range []struct{ method, path string }{
		{http.MethodPost, "/api/option/waffo-pancake/catalog"},
		{http.MethodGet, "/api/option/waffo-pancake/subscription-product-options"},
		{http.MethodPost, "/api/option/waffo-pancake/save"},
	} {
		name := route.method + " " + route.path
		for caller, token := range map[string]string{"admin": adminToken, "deputy": deputyToken} {
			response := routerRequest(engine, route.method, route.path, token)
			assert.Equal(t, http.StatusForbidden, response.Code, "%s %s", name, caller)
			assert.Contains(t, response.Body.String(), "Unauthorized, insufficient privileges", "%s %s", name, caller)
		}
		for caller, token := range map[string]string{"root": rootToken, "admin granted payment_gateway": grantedToken} {
			response := routerRequest(engine, route.method, route.path, token)
			assert.NotEqual(t, http.StatusForbidden, response.Code, "%s %s: %s", name, caller, response.Body.String())
		}
	}
	// The compliance confirmation is session only and needs
	// payment_gateway:write.
	response := routerRequest(engine, http.MethodPost, "/api/option/payment_compliance", plainAdminSession)
	assert.Equal(t, http.StatusForbidden, response.Code)
	assert.Contains(t, response.Body.String(), "Unauthorized, insufficient privileges")
	response = routerRequest(engine, http.MethodPost, "/api/option/payment_compliance", grantedToken)
	assert.Contains(t, response.Body.String(), `"code":"AUTH_SESSION_REQUIRED"`)
	response = routerRequest(engine, http.MethodPost, "/api/option/payment_compliance", adminSession)
	assert.NotEqual(t, http.StatusForbidden, response.Code, response.Body.String())
}

type pancakeTransport struct{ merchants []string }

func (transport *pancakeTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	transport.merchants = append(transport.merchants, request.Header.Get("X-Merchant-Id"))
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Request: request,
		Body: io.NopCloser(strings.NewReader(`{"data":{"stores":[{"id":"STO_1","name":"Shop","status":"active"}]}}`))}, nil
}

// The Waffo Pancake catalog checks a private key typed on the settings page.
// The key travels in the request body, a caller with payment_gateway:read may
// send it, and neither the access log nor the audit log keeps it.
func TestWaffoPancakeCatalogKeepsThePrivateKeyOutOfLogs(t *testing.T) {
	db := setupRouterAuthzTest(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	encoded, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	privateKey := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded}))
	keyLine := strings.Split(privateKey, "\n")[1]

	transport := &pancakeTransport{}
	previousTransport, previousWriter, previousErrorWriter := http.DefaultClient.Transport, gin.DefaultWriter, gin.DefaultErrorWriter
	previousMerchant, previousKey := setting.WaffoPancakeMerchantID, setting.WaffoPancakePrivateKey
	t.Cleanup(func() {
		http.DefaultClient.Transport, gin.DefaultWriter, gin.DefaultErrorWriter = previousTransport, previousWriter, previousErrorWriter
		setting.WaffoPancakeMerchantID, setting.WaffoPancakePrivateKey = previousMerchant, previousKey
	})
	var logged bytes.Buffer
	http.DefaultClient.Transport, gin.DefaultWriter, gin.DefaultErrorWriter = transport, &logged, &logged
	setting.WaffoPancakeMerchantID, setting.WaffoPancakePrivateKey = "MER_0000000000000000000002", privateKey

	server := gin.New()
	middleware.SetUpLogger(server)
	server.NoRoute(gin.WrapH(newAccessTokenScopeTestEngine(t)))
	readerID, token := createRouterTokenUser(t, db, "catalog-reader", common.RoleAdminUser, "payment_gateway:read")
	require.NoError(t, authz.SetUserPermissions(readerID, authz.PermissionsMap{authz.ResourcePaymentGateway: {authz.ActionRead: true}}))
	typed, err := common.Marshal(map[string]string{"merchant_id": "MER_0000000000000000000001", "private_key": privateKey})
	require.NoError(t, err)

	for _, tc := range []struct{ name, body string }{
		{"typed credentials", string(typed)},
		{"blank credentials", `{"merchant_id":"","private_key":""}`},
		{"no body", ""},
	} {
		request := httptest.NewRequest(http.MethodPost, "/api/option/waffo-pancake/catalog", strings.NewReader(tc.body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		require.Equal(t, http.StatusOK, response.Code, tc.name)
		assert.JSONEq(t, `{"message":"success","data":{"stores":[{"id":"STO_1","name":"Shop","status":"active","prodEnabled":false,"onetimeProducts":null}]}}`, response.Body.String(), tc.name)
	}
	assert.Equal(t, []string{"MER_0000000000000000000001", "MER_0000000000000000000002", "MER_0000000000000000000002"}, transport.merchants)

	// A browser tab opened before the upgrade still sends the GET.
	request := httptest.NewRequest(http.MethodGet, "/api/option/waffo-pancake/catalog?"+url.Values{"merchant_id": {"MER_0000000000000000000001"}, "private_key": {privateKey}}.Encode(), nil)
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	assert.Equal(t, http.StatusNotFound, response.Code)
	assert.Len(t, transport.merchants, 3)

	assert.Contains(t, logged.String(), "GET /api/option/waffo-pancake/catalog?merchant_id=MER_0000000000000000000001&private_key=%2A%2A%2Amasked%2A%2A%2A\n")
	assert.NotContains(t, logged.String(), keyLine)
	assert.NotContains(t, logged.String(), url.QueryEscape(keyLine))
	var audits []model.AuditLog
	require.NoError(t, db.Order("id").Find(&audits).Error)
	require.NotEmpty(t, audits)
	stored, err := common.Marshal(audits)
	require.NoError(t, err)
	assert.Contains(t, string(stored), "POST /api/option/waffo-pancake/catalog")
	assert.NotContains(t, string(stored), keyLine)
}

// The redemption code routes keep their guard; the admin default is gone, so
// an admin is refused unless root granted one action.
func TestRedemptionRoutesRefuseAdminsByDefault(t *testing.T) {
	db := setupRouterAuthzTest(t)
	require.NoError(t, db.AutoMigrate(&model.Redemption{}))
	engine := newAccessTokenScopeTestEngine(t)
	scopes := []string{"redemption:read", "redemption:write"}
	_, rootToken := createRouterTokenUser(t, db, "codes-root", common.RoleRootUser, scopes...)
	_, adminToken := createRouterTokenUser(t, db, "codes-admin", common.RoleAdminUser, scopes...)
	readerID, readerToken := createRouterTokenUser(t, db, "codes-reader", common.RoleAdminUser, scopes...)
	require.NoError(t, authz.SetUserPermissions(readerID, authz.PermissionsMap{authz.ResourceRedemption: {authz.ActionRead: true}}))
	deputyID, deputyToken := createRouterTokenUser(t, db, "codes-deputy", common.RoleAdminUser, scopes...)
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error { return authz.AssignDeputyInTx(tx, deputyID) }))

	for _, tc := range []struct {
		caller, token, method string
		want                  int
	}{
		{"admin list", adminToken, http.MethodGet, http.StatusForbidden},
		{"admin create", adminToken, http.MethodPost, http.StatusForbidden},
		{"root list", rootToken, http.MethodGet, http.StatusOK},
		{"granted admin list", readerToken, http.MethodGet, http.StatusOK},
		{"granted admin create", readerToken, http.MethodPost, http.StatusForbidden},
		{"deputy list", deputyToken, http.MethodGet, http.StatusForbidden},
	} {
		response := routerRequest(engine, tc.method, "/api/redemption/", tc.token)
		assert.Equal(t, tc.want, response.Code, "%s: %s", tc.caller, response.Body.String())
	}
}

// Revealing a channel key needs channel:secret_view (an admin default that
// root can turn off) and keeps the step-up verification, which accepts only
// two-factor or passkey.
func TestChannelKeyRouteFollowsSecretView(t *testing.T) {
	db := setupRouterAuthzTest(t)
	require.NoError(t, db.AutoMigrate(&model.TwoFA{}, &model.PasskeyCredential{}, &model.AuthFlow{}, &model.Channel{}))
	engine := newAccessTokenScopeTestEngine(t)
	adminSession := routerSessionToken(t, db, "key-admin", common.RoleAdminUser)
	denied := &model.User{Username: "key-admin-denied", Password: "password-placeholder", Role: common.RoleAdminUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1, AffCode: "router-key-admin-denied"}
	require.NoError(t, db.Create(denied).Error)
	require.NoError(t, authz.SetUserPermissions(denied.Id, authz.PermissionsMap{authz.ResourceChannel: {authz.ActionSecretView: false}}))
	deniedSession := routerSessionTokenFor(t, denied.Id)

	response := routerRequest(engine, http.MethodPost, "/api/channel/1/key", adminSession)
	assert.Equal(t, http.StatusForbidden, response.Code)
	assert.Contains(t, response.Body.String(), `"code":"SECURITY_PROOF_REQUIRED"`, "an admin reaches the step-up")
	response = routerRequest(engine, http.MethodPost, "/api/channel/1/key", deniedSession)
	assert.Equal(t, http.StatusForbidden, response.Code)
	assert.NotContains(t, response.Body.String(), "SECURITY_PROOF_REQUIRED")
	assert.Contains(t, response.Body.String(), "Unauthorized, insufficient privileges")

	admin := &model.User{Username: "key-admin-2fa", Password: "password-placeholder", Role: common.RoleAdminUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1, AffCode: "router-key-admin-2fa"}
	require.NoError(t, db.Create(admin).Error)
	require.NoError(t, db.Create(&model.TwoFA{UserId: admin.Id, Secret: "JBSWY3DPEHPK3PXP", IsEnabled: true}).Error)
	requirements, err := service.GetVerificationRequirements(service.AuthIdentity{UserID: admin.Id, UserAuthVersion: 1}, service.VerificationScopeChannelKeyRead)
	require.NoError(t, err)
	methods := []string{}
	for _, method := range requirements.Methods {
		methods = append(methods, method.Method)
	}
	assert.Equal(t, []string{service.VerificationMethodTwoFA}, methods)
	require.NoError(t, authz.SetUserPermissions(admin.Id, authz.PermissionsMap{authz.ResourceChannel: {authz.ActionSecretView: false}}))
	_, err = service.GetVerificationRequirements(service.AuthIdentity{UserID: admin.Id, UserAuthVersion: 1}, service.VerificationScopeChannelKeyRead)
	assert.ErrorIs(t, err, service.ErrVerificationForbidden)
}

// A token without channel:sensitive_write reads and changes a channel like an
// administrator without that permission, whatever its owner may do.
func TestChannelSettingsFollowAccessTokenScopes(t *testing.T) {
	db := setupRouterAuthzTest(t)
	require.NoError(t, db.AutoMigrate(&model.Channel{}, &model.Ability{}, &model.ChannelQuotaLimit{}, &model.SystemTaskLock{}))
	engine := newAccessTokenScopeTestEngine(t)
	stored := model.Channel{Type: 1, Name: "scoped", Models: "test-model", Group: "default", Key: "channel-key", BaseURL: new("https://api.example.com"), HeaderOverride: new(`{"X-Key":"hidden-header"}`)}
	require.NoError(t, db.Create(&stored).Error)
	send := func(token, method, path, body string) string {
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, request)
		return response.Body.String()
	}
	_, routing := createRouterTokenUser(t, db, "channel-routing", common.RoleRootUser, "channel:read", "channel:write")
	_, full := createRouterTokenUser(t, db, "channel-full", common.RoleRootUser, "channel:read", "channel:write", "channel:sensitive_write")
	path := "/api/channel/" + strconv.Itoa(stored.Id)
	assert.NotContains(t, send(routing, http.MethodGet, path, ""), "hidden-header")
	assert.Contains(t, send(full, http.MethodGet, path, ""), "hidden-header")

	assert.Contains(t, send(routing, http.MethodPut, "/api/channel/", fmt.Sprintf(`{"id":%d,"name":"renamed"}`, stored.Id)), `"success":true`)
	redirect := fmt.Sprintf(`{"id":%d,"base_url":"https://other.example.com"}`, stored.Id)
	assert.Contains(t, send(routing, http.MethodPut, "/api/channel/", redirect), `"success":false`)
	var after model.Channel
	require.NoError(t, db.First(&after, stored.Id).Error)
	assert.Equal(t, "renamed", after.Name)
	assert.Equal(t, stored.BaseURL, after.BaseURL)
	assert.Equal(t, stored.HeaderOverride, after.HeaderOverride)
	assert.Contains(t, send(full, http.MethodPut, "/api/channel/", redirect), `"success":true`)
}

func TestDashboardPOSTAliases(t *testing.T) {
	engine := newAccessTokenScopeTestEngine(t)
	handlers := make(map[string]string)
	for _, route := range engine.Routes() {
		handlers[route.Method+" "+route.Path] = route.Handler
	}
	samplePath := strings.NewReplacer(
		":id", "42", ":provider_id", "7", ":sid", "session", ":binding_type", "email",
		":node_name", "node-a", ":key", "example", ":version", "1.0.0", ":source", "example", ":save_id", "save",
	)
	for _, tc := range []struct{ original, postPath string }{
		{"DELETE /api/channel/save/:save_id", "/api/channel/save/:save_id/withdraw"},
		{"DELETE /api/user/sessions/:sid", "/api/user/sessions/:sid/revoke"},
		{"DELETE /api/user/self", "/api/user/self/close"},
		{"PATCH /api/user/access_tokens/:id", "/api/user/access_tokens/:id/update"},
		{"DELETE /api/user/access_tokens/:id", "/api/user/access_tokens/:id/delete"},
		{"DELETE /api/user/access_tokens/legacy", "/api/user/access_tokens/legacy/revoke"},
		{"DELETE /api/user/passkey", "/api/user/passkey/remove"},
		{"DELETE /api/user/oauth/bindings/:provider_id", "/api/user/oauth/bindings/:provider_id/unbind"},
		{"DELETE /api/user/:id/oauth/bindings/:provider_id", "/api/user/:id/oauth/bindings/:provider_id/unbind"},
		{"DELETE /api/user/:id/bindings/:binding_type", "/api/user/:id/bindings/:binding_type/clear"},
		{"DELETE /api/user/:id", "/api/user/:id/delete"},
		{"DELETE /api/user/:id/reset_passkey", "/api/user/:id/reset_passkey"},
		{"DELETE /api/user/:id/2fa", "/api/user/:id/2fa/disable"},
		{"PATCH /api/subscription/admin/plans/:id", "/api/subscription/admin/plans/:id/status"},
		{"DELETE /api/subscription/admin/user_subscriptions/:id", "/api/subscription/admin/user_subscriptions/:id/delete"},
		{"PATCH /api/option/request_policy", "/api/option/request_policy"},
		{"PATCH /api/option/model_pricing", "/api/option/model_pricing"},
		{"DELETE /api/option/channel_affinity_cache", "/api/option/channel_affinity_cache/clear"},
		{"DELETE /api/custom-oauth-provider/:id", "/api/custom-oauth-provider/:id/delete"},
		{"DELETE /api/performance/disk_cache", "/api/performance/disk_cache/clear"},
		{"DELETE /api/performance/logs", "/api/performance/logs/clear"},
		{"DELETE /api/plugin/task/:key/versions/:version", "/api/plugin/task/:key/versions/:version/delete"},
		{"DELETE /api/token/:id", "/api/token/:id/delete"},
		{"DELETE /api/redemption/invalid", "/api/redemption/invalid/clear"},
		{"DELETE /api/redemption/:id", "/api/redemption/:id/delete"},
		{"DELETE /api/system-task/history", "/api/system-task/history/clear"},
		{"DELETE /api/system-info/stale-instances", "/api/system-info/stale-instances/clear"},
		{"DELETE /api/system-info/instances/:node_name", "/api/system-info/instances/:node_name/delete"},
		{"DELETE /api/prefill_group/:id", "/api/prefill_group/:id/delete"},
		{"DELETE /api/vendors/:id", "/api/vendors/:id/delete"},
		{"DELETE /api/models/:id", "/api/models/:id/delete"},
		{"DELETE /api/deployments/:id", "/api/deployments/:id/delete"},
		{"DELETE /api/channel/disabled", "/api/channel/disabled/clear"},
		{"DELETE /api/channel/:id", "/api/channel/:id/actions/delete"},
		{"DELETE /api/channel/ollama/delete", "/api/channel/ollama/delete"},
		{"DELETE /api/request_details/users/:id/records", "/api/request_details/users/:id/records/delete"},
		{"DELETE /api/fingerprints/admin/references/:id", "/api/fingerprints/admin/references/:id/delete"},
		{"DELETE /api/fingerprints/admin/audit-targets/:id", "/api/fingerprints/admin/audit-targets/:id/delete"},
		{"DELETE /api/fingerprints/admin/vendor-keys/:source", "/api/fingerprints/admin/vendor-keys/:source/delete"},
		{"DELETE /api/fingerprints/admin/registration-queue/:id", "/api/fingerprints/admin/registration-queue/:id/delete"},
	} {
		t.Run(tc.original, func(t *testing.T) {
			post := "POST " + tc.postPath
			require.NotEmpty(t, handlers[tc.original])
			require.Equal(t, handlers[tc.original], handlers[post])
			originalRule, ok := middleware.AccessTokenRouteRule(tc.original)
			require.True(t, ok)
			postRule, ok := middleware.AccessTokenRouteRule(post)
			require.True(t, ok)
			assert.Equal(t, originalRule, postRule)

			for _, request := range []string{tc.original, post} {
				method, path, _ := strings.Cut(request, " ")
				req := httptest.NewRequest(method, samplePath.Replace(path), nil)
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Set("Origin", "https://other.example")
				rec := httptest.NewRecorder()
				engine.ServeHTTP(rec, req)
				assert.Equal(t, http.StatusUnauthorized, rec.Code, request)
			}
		})
	}
}

func TestDashboardPOSTAuthorizationAndAudit(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.UserAccessToken{}, &model.AuditLog{}, &model.Option{}, &model.Channel{}, &model.CasbinRule{}, &model.AuthzRole{}))
	common.IsMasterNode = true // authz.Init writes the roles; the fixture restores it
	require.NoError(t, authz.Init(model.DB))
	engine := gin.New()
	SetApiRouter(engine)
	user := model.User{Username: "post-user", AffCode: "post", Role: common.RoleRootUser, Group: "default", Status: common.UserStatusEnabled}
	require.NoError(t, model.DB.Create(&user).Error)
	raw := model.AccessTokenPrefix + strings.Repeat("a", 43)
	token := model.UserAccessToken{Name: "dashboard", TokenHash: model.AccessTokenFingerprint(raw), TokenHint: model.AccessTokenHint(raw)}
	require.NoError(t, token.SetScopes([]string{"api_key:write", "account_security:write", "ops:write", "option:write", "billing:write"}))
	require.NoError(t, model.CreateUserAccessToken(user.Id, &token, service.AccessTokenMaxPerUser))

	for _, tc := range []struct{ path, code string }{
		{"/api/models/42/delete", "ACCESS_TOKEN_SCOPE_DENIED"},
		{"/api/channel/42/actions/delete", "ACCESS_TOKEN_SCOPE_DENIED"},
		{"/api/user/access_tokens/1/update", "AUTH_SESSION_REQUIRED"},
		{"/api/user/access_tokens/1/delete", "AUTH_SESSION_REQUIRED"},
		{"/api/user/self/close", "SECURITY_PROOF_REQUIRED"},
	} {
		req := httptest.NewRequest(http.MethodPost, tc.path, nil)
		req.Header.Set("Authorization", "Bearer "+raw)
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		require.Equal(t, http.StatusForbidden, rec.Code, tc.path)
		assert.Contains(t, rec.Body.String(), tc.code)
	}

	// A stale pricing change has the same conflict contract over both methods.
	const stale = `{"changes":[{"model_name":"example","expected_version":"outdated","pricing":{"ModelPrice":0.5}}]}`
	for _, method := range []string{http.MethodPatch, http.MethodPost} {
		req := httptest.NewRequest(method, "/api/option/model_pricing", strings.NewReader(stale))
		req.Header.Set("Authorization", "Bearer "+raw)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		require.Equal(t, http.StatusConflict, rec.Code, "%s %s", method, rec.Body.String())
		assert.Contains(t, rec.Body.String(), "The prices of example were changed in the meantime.")
	}

	key := model.Token{UserId: user.Id, Name: "test", Key: "dashboard-test-key"}
	require.NoError(t, model.DB.Create(&key).Error)
	for _, tc := range []struct {
		path, action string
		success      bool
	}{
		{"/api/token/" + strconv.Itoa(key.Id) + "/delete", "token.delete", true},
		{"/api/performance/logs/clear?mode=invalid", "performance.clear_logs", false},
	} {
		req := httptest.NewRequest(http.MethodPost, tc.path, nil)
		req.Header.Set("Authorization", "Bearer "+raw)
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, tc.path)
		var entries []model.AuditLog
		require.NoError(t, model.LOG_DB.Where("action = ?", tc.action).Find(&entries).Error)
		require.Len(t, entries, 1)
		assert.Equal(t, http.MethodPost, entries[0].Method)
		assert.Equal(t, tc.success, entries[0].Success)
	}
	var count int64
	require.NoError(t, model.DB.Model(&model.Token{}).Where("id = ?", key.Id).Count(&count).Error)
	assert.Zero(t, count)
}
