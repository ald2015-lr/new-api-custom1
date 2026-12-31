package middleware

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"
)

type accessTokenRuleKind int

const (
	// accessTokenRuleScope requires the token to carry scope.
	accessTokenRuleScope accessTokenRuleKind = iota + 1
	// accessTokenRuleAny accepts every valid scoped token; the handler applies
	// its own checks.
	accessTokenRuleAny
	// accessTokenRuleSession rejects every access token, legacy ones included.
	accessTokenRuleSession
)

type accessTokenRouteRule struct {
	kind  accessTokenRuleKind
	scope string
}

var (
	accessTokenAnyRule     = accessTokenRouteRule{kind: accessTokenRuleAny}
	accessTokenSessionRule = accessTokenRouteRule{kind: accessTokenRuleSession}
)

func accessTokenScopeRule(scope string) accessTokenRouteRule {
	return accessTokenRouteRule{kind: accessTokenRuleScope, scope: scope}
}

// accessTokenRouteRules declares the token rule of every dashboard route that
// is not guarded by RequirePermission, keyed by method and gin full path.
// Casbin-guarded routes declare themselves through
// DeclareAccessTokenPermissionRoute when they are registered.
var accessTokenRouteRules = map[string]accessTokenRouteRule{
	// router/api-router.go: top level
	"GET /api/models":                     accessTokenScopeRule("profile:read"),
	"GET /api/status/test":                accessTokenScopeRule("log:read"),
	"GET /api/pricing":                    accessTokenAnyRule,
	"GET /api/perf-metrics/summary":       accessTokenAnyRule,
	"GET /api/perf-metrics":               accessTokenAnyRule,
	"GET /api/rankings":                   accessTokenAnyRule,
	"POST /api/oauth/state":               accessTokenSessionRule,
	"POST /api/oauth/email/bind/start":    accessTokenScopeRule("account_security:write"),
	"POST /api/oauth/email/bind/resend":   accessTokenScopeRule("account_security:write"),
	"POST /api/oauth/email/bind":          accessTokenScopeRule("account_security:write"),
	"POST /api/oauth/wechat/bind":         accessTokenScopeRule("account_security:write"),
	"POST /api/oauth/telegram/bind/start": accessTokenSessionRule,
	"GET /api/oauth/:provider":            accessTokenSessionRule,
	"GET /api/verify/methods":             accessTokenAnyRule,
	"POST /api/verify":                    accessTokenAnyRule,
	"POST /api/verify/session":            accessTokenSessionRule,

	// router/api-router.go: /api/user (self)
	"GET /api/user/sessions":                       accessTokenSessionRule,
	"DELETE /api/user/sessions/:sid":               accessTokenSessionRule,
	"POST /api/user/sessions/revoke-others":        accessTokenSessionRule,
	"GET /api/user/self/groups":                    accessTokenScopeRule("profile:read"),
	"GET /api/user/self":                           accessTokenScopeRule("profile:read"),
	"GET /api/user/models":                         accessTokenScopeRule("profile:read"),
	"PUT /api/user/self":                           accessTokenScopeRule("profile:write"),
	"DELETE /api/user/self":                        accessTokenScopeRule("account_security:write"),
	"GET /api/user/access_tokens":                  accessTokenSessionRule,
	"GET /api/user/access_tokens/catalog":          accessTokenSessionRule,
	"GET /api/user/access_tokens/scopes":           accessTokenSessionRule,
	"POST /api/user/access_tokens":                 accessTokenSessionRule,
	"PATCH /api/user/access_tokens/:id":            accessTokenSessionRule,
	"DELETE /api/user/access_tokens/:id":           accessTokenSessionRule,
	"DELETE /api/user/access_tokens/legacy":        accessTokenSessionRule,
	"GET /api/user/passkey":                        accessTokenScopeRule("account_security:read"),
	"POST /api/user/passkey/register/begin":        accessTokenScopeRule("account_security:write"),
	"POST /api/user/passkey/register/finish":       accessTokenScopeRule("account_security:write"),
	"POST /api/user/passkey/verify/begin":          accessTokenAnyRule,
	"POST /api/user/passkey/verify/finish":         accessTokenAnyRule,
	"DELETE /api/user/passkey":                     accessTokenScopeRule("account_security:write"),
	"GET /api/user/aff":                            accessTokenScopeRule("wallet:read"),
	"GET /api/user/topup/info":                     accessTokenScopeRule("wallet:read"),
	"GET /api/user/topup/self":                     accessTokenScopeRule("wallet:read"),
	"POST /api/user/topup":                         accessTokenScopeRule("wallet:write"),
	"POST /api/user/pay":                           accessTokenScopeRule("wallet:write"),
	"POST /api/user/amount":                        accessTokenScopeRule("wallet:read"),
	"POST /api/user/stripe/pay":                    accessTokenScopeRule("wallet:write"),
	"POST /api/user/stripe/amount":                 accessTokenScopeRule("wallet:read"),
	"POST /api/user/creem/pay":                     accessTokenScopeRule("wallet:write"),
	"POST /api/user/waffo/amount":                  accessTokenScopeRule("wallet:read"),
	"POST /api/user/waffo/pay":                     accessTokenScopeRule("wallet:write"),
	"POST /api/user/waffo-pancake/amount":          accessTokenScopeRule("wallet:read"),
	"POST /api/user/waffo-pancake/pay":             accessTokenScopeRule("wallet:write"),
	"POST /api/user/aff_transfer":                  accessTokenScopeRule("wallet:write"),
	"PUT /api/user/setting":                        accessTokenScopeRule("profile:write"),
	"POST /api/user/notice_popup/ack":              accessTokenSessionRule,
	"GET /api/user/2fa/status":                     accessTokenScopeRule("account_security:read"),
	"POST /api/user/2fa/setup":                     accessTokenScopeRule("account_security:write"),
	"POST /api/user/2fa/enable":                    accessTokenScopeRule("account_security:write"),
	"POST /api/user/2fa/disable":                   accessTokenScopeRule("account_security:write"),
	"POST /api/user/2fa/backup_codes":              accessTokenScopeRule("account_security:write"),
	"GET /api/user/checkin":                        accessTokenScopeRule("wallet:read"),
	"POST /api/user/checkin":                       accessTokenScopeRule("wallet:write"),
	"GET /api/user/bonus":                          accessTokenScopeRule("wallet:read"),
	"GET /api/user/empty_refund":                   accessTokenSessionRule,
	"GET /api/user/empty_refund/scan":              accessTokenSessionRule,
	"POST /api/user/empty_refund":                  accessTokenSessionRule,
	"GET /api/user/empty_refund/history":           accessTokenSessionRule,
	"GET /api/user/empty_refund/history/:id":       accessTokenSessionRule,
	"GET /api/user/oauth/bindings":                 accessTokenScopeRule("account_security:read"),
	"DELETE /api/user/oauth/bindings/:provider_id": accessTokenScopeRule("account_security:write"),

	// router/api-router.go: /api/user (admin)
	"GET /api/user/":                                   accessTokenScopeRule("user:read"),
	"GET /api/user/search":                             accessTokenScopeRule("user:read"),
	"GET /api/user/:id/oauth/bindings":                 accessTokenScopeRule("user:read"),
	"DELETE /api/user/:id/oauth/bindings/:provider_id": accessTokenScopeRule("user:write"),
	"DELETE /api/user/:id/bindings/:binding_type":      accessTokenScopeRule("user:write"),
	"PUT /api/user/:id/email":                          accessTokenScopeRule("user:write"),
	"GET /api/user/:id":                                accessTokenScopeRule("user:read"),
	"GET /api/user/:id/ips":                            accessTokenScopeRule("user:read"),  // root only
	"GET /api/user_ips":                                accessTokenScopeRule("user:read"),  // root only
	"PUT /api/request_details/users/:id":               accessTokenScopeRule("user:write"), // root only
	"DELETE /api/request_details/users/:id/records":    accessTokenScopeRule("user:write"), // root only
	"POST /api/user/":                                  accessTokenScopeRule("user:write"),
	"POST /api/user/manage":                            accessTokenScopeRule("user:write"),
	"POST /api/user/manage/batch":                      accessTokenScopeRule("user:write"),
	"PUT /api/user/":                                   accessTokenScopeRule("user:write"),
	"DELETE /api/user/:id":                             accessTokenScopeRule("user:write"),
	"DELETE /api/user/:id/reset_passkey":               accessTokenScopeRule("user:write"),
	"GET /api/user/2fa/stats":                          accessTokenScopeRule("user:read"),
	"DELETE /api/user/:id/2fa":                         accessTokenScopeRule("user:write"),

	// router/api-router.go: /api/subscription
	"GET /api/subscription/plans":              accessTokenScopeRule("wallet:read"),
	"GET /api/subscription/self":               accessTokenScopeRule("wallet:read"),
	"PUT /api/subscription/self/preference":    accessTokenScopeRule("wallet:write"),
	"POST /api/subscription/balance/pay":       accessTokenScopeRule("wallet:write"),
	"POST /api/subscription/epay/pay":          accessTokenScopeRule("wallet:write"),
	"POST /api/subscription/stripe/pay":        accessTokenScopeRule("wallet:write"),
	"POST /api/subscription/creem/pay":         accessTokenScopeRule("wallet:write"),
	"POST /api/subscription/waffo-pancake/pay": accessTokenScopeRule("wallet:write"),

	// router/api-router.go: /api/option. The other option, custom OAuth,
	// price sync, performance, system task, system information, plugin and
	// model audit routes are Casbin-guarded and declare themselves; the
	// payment compliance confirmation keeps refusing every access token and
	// also requires payment_gateway:write (router/api-router.go).
	"POST /api/option/payment_compliance": accessTokenSessionRule,

	// router/api-router.go: /api/fingerprints/admin. Genesis, key changes and
	// the evaluation import refuse every access token: a leaked token must
	// not be enough for an irreversible or trust-changing step. The LINEUP
	// batch review returns and alters decrypted secret sessions and the
	// filler spot check returns item text, so only a browser session may
	// read or decide them. They also require their model_audit permission.
	"POST /api/fingerprints/admin/log/init":                  accessTokenSessionRule,
	"POST /api/fingerprints/admin/log/keys":                  accessTokenSessionRule,
	"POST /api/fingerprints/admin/evals/import":              accessTokenSessionRule,
	"GET /api/fingerprints/admin/batches/:batch_id/review":   accessTokenSessionRule,
	"POST /api/fingerprints/admin/batches/:batch_id/review":  accessTokenSessionRule,
	"GET /api/fingerprints/admin/fillers/:corpus_id/review":  accessTokenSessionRule,
	"POST /api/fingerprints/admin/fillers/:corpus_id/review": accessTokenSessionRule,

	// router/api-router.go: /api/fingerprints/log (dt §9.1). These rules
	// apply only while the log is not public: FingerprintPublicLog then
	// requires model_audit:read.
	"GET /api/fingerprints/log/checkpoint":        accessTokenScopeRule(service.AccessTokenScopeOf(authz.ModelAuditRead)),
	"GET /api/fingerprints/log/checkpoints":       accessTokenScopeRule(service.AccessTokenScopeOf(authz.ModelAuditRead)),
	"GET /api/fingerprints/log/checkpoints/:size": accessTokenScopeRule(service.AccessTokenScopeOf(authz.ModelAuditRead)),
	"GET /api/fingerprints/log/entries":           accessTokenScopeRule(service.AccessTokenScopeOf(authz.ModelAuditRead)),
	"GET /api/fingerprints/log/entries/:index":    accessTokenScopeRule(service.AccessTokenScopeOf(authz.ModelAuditRead)),
	"GET /api/fingerprints/log/proof/inclusion":   accessTokenScopeRule(service.AccessTokenScopeOf(authz.ModelAuditRead)),
	"GET /api/fingerprints/log/proof/consistency": accessTokenScopeRule(service.AccessTokenScopeOf(authz.ModelAuditRead)),
	"GET /api/fingerprints/log/anchors":           accessTokenScopeRule(service.AccessTokenScopeOf(authz.ModelAuditRead)),
	"GET /api/fingerprints/log/anchors/:id/ots":   accessTokenScopeRule(service.AccessTokenScopeOf(authz.ModelAuditRead)),
	"GET /api/fingerprints/log/pubkeys":           accessTokenScopeRule(service.AccessTokenScopeOf(authz.ModelAuditRead)),
	// The model status summary (FingerprintPublicStatus): signed-in users
	// while the page is open to them, admins with model_audit:read otherwise;
	// read like the caller's own model list.
	"GET /api/fingerprints/models": accessTokenScopeRule("profile:read"),

	// router/channel-router.go: the key route keeps its own scope rule; it is
	// guarded by RequirePermission(channel:secret_view) and the step-up.
	"POST /api/channel/:id/key": accessTokenScopeRule(service.AccessTokenScopeOf(authz.ChannelSecretView)),

	// router/authz-router.go
	"GET /api/authz/catalog": accessTokenScopeRule("user:read"),

	// router/api-router.go: /api/token
	"GET /api/token/":            accessTokenScopeRule("api_key:read"),
	"GET /api/token/search":      accessTokenScopeRule("api_key:read"),
	"GET /api/token/auto-groups": accessTokenScopeRule("api_key:read"),
	"GET /api/token/:id":         accessTokenScopeRule("api_key:read"),
	"POST /api/token/:id/key":    accessTokenScopeRule("api_key:reveal"),
	"POST /api/token/":           accessTokenScopeRule("api_key:write"),
	"PUT /api/token/":            accessTokenScopeRule("api_key:write"),
	"DELETE /api/token/:id":      accessTokenScopeRule("api_key:write"),
	"POST /api/token/batch":      accessTokenScopeRule("api_key:write"),
	"POST /api/token/batch/keys": accessTokenScopeRule("api_key:reveal"),

	// router/api-router.go: /api/audit, /api/log, /api/data
	"GET /api/audit/self":                       accessTokenScopeRule("usage:read"),
	"GET /api/log/":                             accessTokenScopeRule("log:read"),
	"GET /api/log/stat":                         accessTokenScopeRule("log:read"),
	"GET /api/log/self/stat":                    accessTokenScopeRule("usage:read"),
	"GET /api/log/channel_affinity_usage_cache": accessTokenScopeRule("log:read"),
	"GET /api/log/search":                       accessTokenScopeRule("log:read"),
	"GET /api/log/self":                         accessTokenScopeRule("usage:read"),
	"GET /api/log/self/search":                  accessTokenScopeRule("usage:read"),
	"GET /api/log/export":                       accessTokenScopeRule("log:read"),
	"GET /api/log/self/export":                  accessTokenScopeRule("usage:read"),
	"GET /api/data/":                            accessTokenScopeRule("log:read"),
	"GET /api/data/perf-metrics/summary":        accessTokenScopeRule("log:read"),
	"GET /api/data/users":                       accessTokenScopeRule("log:read"),
	"GET /api/data/self":                        accessTokenScopeRule("usage:read"),
	"GET /api/data/flow":                        accessTokenScopeRule("log:read"),
	"GET /api/data/flow/self":                   accessTokenScopeRule("usage:read"),

	// router/api-router.go: /api/group, /api/prefill_group
	"GET /api/group/":               accessTokenScopeRule("group:read"),
	"GET /api/prefill_group/":       accessTokenScopeRule("group:read"),
	"POST /api/prefill_group/":      accessTokenScopeRule("group:write"),
	"PUT /api/prefill_group/":       accessTokenScopeRule("group:write"),
	"DELETE /api/prefill_group/:id": accessTokenScopeRule("group:write"),

	// router/api-router.go: /api/mj, /api/task
	"GET /api/mj/self":                 accessTokenScopeRule("usage:read"),
	"GET /api/mj/":                     accessTokenScopeRule("log:read"),
	"GET /api/task/self":               accessTokenScopeRule("usage:read"),
	"GET /api/task":                    accessTokenScopeRule("log:read"),
	"GET /api/task/:task_id/artifacts": accessTokenScopeRule("usage:read"),

	// router/api-router.go: /api/vendors, /api/models (admin)
	"POST /api/vendors/operations/preview":  accessTokenScopeRule("model:read"),
	"POST /api/vendors/operations":          accessTokenScopeRule("model:write"),
	"GET /api/vendors/":                     accessTokenScopeRule("model:read"),
	"GET /api/vendors/search":               accessTokenScopeRule("model:read"),
	"GET /api/vendors/:id":                  accessTokenScopeRule("model:read"),
	"POST /api/vendors/":                    accessTokenScopeRule("model:write"),
	"PUT /api/vendors/":                     accessTokenScopeRule("model:write"),
	"DELETE /api/vendors/:id":               accessTokenScopeRule("model:write"),
	"GET /api/models/sync_upstream/preview": accessTokenScopeRule("model:read"),
	"POST /api/models/sync_upstream":        accessTokenScopeRule("model:write"),
	"POST /api/models/delete":               accessTokenScopeRule("model:write"),
	"GET /api/models/missing":               accessTokenScopeRule("model:read"),
	"GET /api/models/square_usage":          accessTokenScopeRule("log:read"),
	"GET /api/models/":                      accessTokenScopeRule("model:read"),
	"GET /api/models/search":                accessTokenScopeRule("model:read"),
	"GET /api/models/:id":                   accessTokenScopeRule("model:read"),
	"POST /api/models/":                     accessTokenScopeRule("model:write"),
	"PUT /api/models/":                      accessTokenScopeRule("model:write"),
	"DELETE /api/models/:id":                accessTokenScopeRule("model:write"),

	// router/api-router.go: /api/deployments
	"GET /api/deployments/settings":                     accessTokenScopeRule("deployment:read"),
	"POST /api/deployments/settings/test-connection":    accessTokenScopeRule("deployment:write"),
	"GET /api/deployments/":                             accessTokenScopeRule("deployment:read"),
	"GET /api/deployments/search":                       accessTokenScopeRule("deployment:read"),
	"POST /api/deployments/test-connection":             accessTokenScopeRule("deployment:write"),
	"GET /api/deployments/hardware-types":               accessTokenScopeRule("deployment:read"),
	"GET /api/deployments/locations":                    accessTokenScopeRule("deployment:read"),
	"GET /api/deployments/available-replicas":           accessTokenScopeRule("deployment:read"),
	"POST /api/deployments/price-estimation":            accessTokenScopeRule("deployment:read"),
	"GET /api/deployments/check-name":                   accessTokenScopeRule("deployment:read"),
	"POST /api/deployments/":                            accessTokenScopeRule("deployment:write"),
	"GET /api/deployments/:id":                          accessTokenScopeRule("deployment:read"),
	"GET /api/deployments/:id/logs":                     accessTokenScopeRule("deployment:read"),
	"GET /api/deployments/:id/containers":               accessTokenScopeRule("deployment:read"),
	"GET /api/deployments/:id/containers/:container_id": accessTokenScopeRule("deployment:read"),
	"PUT /api/deployments/:id":                          accessTokenScopeRule("deployment:write"),
	"PUT /api/deployments/:id/name":                     accessTokenScopeRule("deployment:write"),
	"POST /api/deployments/:id/extend":                  accessTokenScopeRule("deployment:write"),
	"DELETE /api/deployments/:id":                       accessTokenScopeRule("deployment:write"),

	// router/relay-router.go
	"POST /pg/chat/completions": accessTokenSessionRule,
}

var (
	dashboardRoutesMu    sync.RWMutex
	permissionRouteRules = map[string]accessTokenRouteRule{}
	dashboardPostAliases = map[string]string{}
)

// DeclareDashboardPostAlias binds a POST route to the original operation for
// authorization and audit actions. The actual request method and path remain
// unchanged in the audit log.
func DeclareDashboardPostAlias(method, path, postPath string) {
	original, alias := method+" "+path, "POST "+postPath
	dashboardRoutesMu.Lock()
	defer dashboardRoutesMu.Unlock()
	_, static := accessTokenRouteRules[original]
	if _, permission := permissionRouteRules[original]; !static && !permission {
		panic("missing access token rule for " + original)
	}
	_, static = accessTokenRouteRules[alias]
	if _, permission := permissionRouteRules[alias]; static || permission {
		panic("duplicate dashboard route " + alias)
	}
	if existing, ok := dashboardPostAliases[alias]; ok && existing != original {
		panic("conflicting dashboard alias " + alias)
	}
	dashboardPostAliases[alias] = original
}

func dashboardOperation(key string) string {
	if !strings.HasPrefix(key, "POST ") {
		return key
	}
	dashboardRoutesMu.RLock()
	original, ok := dashboardPostAliases[key]
	dashboardRoutesMu.RUnlock()
	if ok {
		return original
	}
	return key
}

// DeclareAccessTokenPermissionRoute records that the Casbin permission guarding
// a route is also the token scope it requires. It runs while routes are
// registered and panics on conflicting declarations.
func DeclareAccessTokenPermissionRoute(method, fullPath string, permission authz.Permission) {
	key := method + " " + fullPath
	rule := accessTokenScopeRule(service.AccessTokenScopeOf(permission))
	if _, ok := accessTokenRouteRules[key]; ok {
		panic(fmt.Sprintf("access token route %s is declared twice", key))
	}
	dashboardRoutesMu.Lock()
	defer dashboardRoutesMu.Unlock()
	if existing, ok := permissionRouteRules[key]; ok && existing != rule {
		panic(fmt.Sprintf("access token route %s is declared with %s and %s", key, existing.scope, rule.scope))
	}
	permissionRouteRules[key] = rule
}

// AccessTokenRouteRule returns the rule for "METHOD /full/path".
func AccessTokenRouteRule(key string) (accessTokenRouteRule, bool) {
	key = dashboardOperation(key)
	if rule, ok := accessTokenRouteRules[key]; ok {
		return rule, true
	}
	dashboardRoutesMu.RLock()
	defer dashboardRoutesMu.RUnlock()
	rule, ok := permissionRouteRules[key]
	return rule, ok
}

// AccessTokenRouteRuleKeys lists every declared route key, sorted.
func AccessTokenRouteRuleKeys() []string {
	dashboardRoutesMu.RLock()
	keys := slices.Collect(maps.Keys(permissionRouteRules))
	keys = slices.AppendSeq(keys, maps.Keys(dashboardPostAliases))
	dashboardRoutesMu.RUnlock()
	keys = slices.AppendSeq(keys, maps.Keys(accessTokenRouteRules))
	slices.Sort(keys)
	return keys
}

// Scope returns the token scope the rule requires, or "" for any/session rules.
func (rule accessTokenRouteRule) Scope() string {
	return rule.scope
}

// Kind names the rule category: "scope", "any" or "session".
func (rule accessTokenRouteRule) Kind() string {
	switch rule.kind {
	case accessTokenRuleScope:
		return "scope"
	case accessTokenRuleAny:
		return "any"
	case accessTokenRuleSession:
		return "session"
	}
	return ""
}
