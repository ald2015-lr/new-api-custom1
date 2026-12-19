package middleware

import (
	"fmt"
	"maps"
	"slices"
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
	"GET /api/user/oauth/bindings":                 accessTokenScopeRule("account_security:read"),
	"DELETE /api/user/oauth/bindings/:provider_id": accessTokenScopeRule("account_security:write"),

	// router/api-router.go: /api/user (admin)
	"GET /api/user/":                                   accessTokenScopeRule("user:read"),
	"GET /api/user/search":                             accessTokenScopeRule("user:read"),
	"GET /api/user/:id/oauth/bindings":                 accessTokenScopeRule("user:read"),
	"DELETE /api/user/:id/oauth/bindings/:provider_id": accessTokenScopeRule("user:write"),
	"DELETE /api/user/:id/bindings/:binding_type":      accessTokenScopeRule("user:write"),
	"GET /api/user/:id":                                accessTokenScopeRule("user:read"),
	"POST /api/user/":                                  accessTokenScopeRule("user:write"),
	"POST /api/user/manage":                            accessTokenScopeRule("user:write"),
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

	// router/api-router.go: /api/option
	"GET /api/option/":                                           accessTokenScopeRule("option:read"),
	"GET /api/option/client_ip":                                  accessTokenScopeRule("option:read"),
	"GET /api/option/request_policy":                             accessTokenScopeRule("option:read"),
	"PATCH /api/option/request_policy":                           accessTokenScopeRule("option:write"),
	"PUT /api/option/":                                           accessTokenScopeRule("option:write"),
	"PUT /api/option/passkey/domains":                            accessTokenScopeRule("option:write"),
	"PUT /api/option/invite_abuse":                               accessTokenScopeRule("option:write"),
	"PUT /api/option/model_square":                               accessTokenScopeRule("option:write"),
	"POST /api/option/notice/popup":                              accessTokenScopeRule("option:write"),
	"POST /api/option/notice/image":                              accessTokenScopeRule("option:write"),
	"GET /api/option/model_pricing":                              accessTokenScopeRule("option:read"),
	"GET /api/option/model_pricing/issues":                       accessTokenScopeRule("option:read"),
	"PATCH /api/option/model_pricing":                            accessTokenScopeRule("option:write"),
	"POST /api/option/model_pricing/convert":                     accessTokenScopeRule("option:read"),
	"POST /api/option/model_pricing/convert_all":                 accessTokenScopeRule("option:write"),
	"POST /api/option/model_pricing/preview":                     accessTokenScopeRule("option:read"),
	"POST /api/option/payment_compliance":                        accessTokenSessionRule,
	"GET /api/option/channel_affinity_cache":                     accessTokenScopeRule("option:read"),
	"DELETE /api/option/channel_affinity_cache":                  accessTokenScopeRule("option:write"),
	"POST /api/option/rest_model_ratio":                          accessTokenScopeRule("option:write"),
	"GET /api/option/waffo-pancake/catalog":                      accessTokenScopeRule("option:read"),
	"POST /api/option/waffo-pancake/pair":                        accessTokenScopeRule("option:write"),
	"POST /api/option/waffo-pancake/save":                        accessTokenScopeRule("option:write"),
	"POST /api/option/waffo-pancake/subscription-product":        accessTokenScopeRule("option:write"),
	"GET /api/option/waffo-pancake/subscription-product-options": accessTokenScopeRule("option:read"),

	// router/api-router.go: /api/custom-oauth-provider, /api/ratio_sync
	"POST /api/custom-oauth-provider/discovery": accessTokenScopeRule("option:write"),
	"GET /api/custom-oauth-provider/":           accessTokenScopeRule("option:read"),
	"GET /api/custom-oauth-provider/:id":        accessTokenScopeRule("option:read"),
	"POST /api/custom-oauth-provider/":          accessTokenScopeRule("option:write"),
	"PUT /api/custom-oauth-provider/:id":        accessTokenScopeRule("option:write"),
	"DELETE /api/custom-oauth-provider/:id":     accessTokenScopeRule("option:write"),
	"GET /api/ratio_sync/channels":              accessTokenScopeRule("option:read"),
	"POST /api/ratio_sync/fetch":                accessTokenScopeRule("option:write"),

	// router/api-router.go: /api/performance, /api/system-task, /api/system-info
	"GET /api/performance/stats":                   accessTokenScopeRule("ops:read"),
	"DELETE /api/performance/disk_cache":           accessTokenScopeRule("ops:write"),
	"POST /api/performance/reset_stats":            accessTokenScopeRule("ops:write"),
	"POST /api/performance/gc":                     accessTokenScopeRule("ops:write"),
	"GET /api/performance/logs":                    accessTokenScopeRule("ops:read"),
	"DELETE /api/performance/logs":                 accessTokenScopeRule("ops:write"),
	"POST /api/system-task/log-cleanup":            accessTokenScopeRule("ops:write"),
	"GET /api/system-task/list":                    accessTokenScopeRule("ops:read"),
	"DELETE /api/system-task/history":              accessTokenScopeRule("ops:write"),
	"GET /api/system-task/current":                 accessTokenScopeRule("ops:read"),
	"GET /api/system-task/:task_id":                accessTokenScopeRule("ops:read"),
	"GET /api/system-info/instances":               accessTokenScopeRule("ops:read"),
	"GET /api/system-info/sync":                    accessTokenScopeRule("ops:read"),
	"DELETE /api/system-info/stale-instances":      accessTokenScopeRule("ops:write"),
	"DELETE /api/system-info/instances/:node_name": accessTokenScopeRule("ops:write"),

	// router/api-router.go: /api/fingerprints/admin (model fingerprint audit)
	"GET /api/fingerprints/admin/references":               accessTokenScopeRule("ops:read"),
	"POST /api/fingerprints/admin/references":              accessTokenScopeRule("ops:write"),
	"PUT /api/fingerprints/admin/references/:id":           accessTokenScopeRule("ops:write"),
	"DELETE /api/fingerprints/admin/references/:id":        accessTokenScopeRule("ops:write"),
	"POST /api/fingerprints/admin/references/:id/plan":     accessTokenScopeRule("ops:write"),
	"POST /api/fingerprints/admin/references/:id/register": accessTokenScopeRule("ops:write"),
	"GET /api/fingerprints/admin/runs":                     accessTokenScopeRule("ops:read"),
	"GET /api/fingerprints/admin/runs/:id":                 accessTokenScopeRule("ops:read"),
	"POST /api/fingerprints/admin/runs/:id/resume":         accessTokenScopeRule("ops:write"),
	"GET /api/fingerprints/admin/baselines":                accessTokenScopeRule("ops:read"),
	"GET /api/fingerprints/admin/baselines/:id":            accessTokenScopeRule("ops:read"),
	"GET /api/fingerprints/admin/batches":                  accessTokenScopeRule("ops:read"),
	"GET /api/fingerprints/admin/methods":                  accessTokenScopeRule("ops:read"),
	"POST /api/fingerprints/admin/methods/activate":        accessTokenScopeRule("ops:write"),
	"GET /api/fingerprints/admin/evals":                    accessTokenScopeRule("ops:read"),
	// Transparency log administration (dt §9.3). Genesis, key changes and
	// the evaluation import refuse every access token: a leaked root token
	// must not be enough for an irreversible or trust-changing step.
	"GET /api/fingerprints/admin/log/status":                 accessTokenScopeRule("ops:read"),
	"POST /api/fingerprints/admin/log/init":                  accessTokenSessionRule,
	"POST /api/fingerprints/admin/log/checkpoint":            accessTokenScopeRule("ops:write"),
	"POST /api/fingerprints/admin/log/anchor":                accessTokenScopeRule("ops:write"),
	"POST /api/fingerprints/admin/log/keys":                  accessTokenSessionRule,
	"POST /api/fingerprints/admin/log/annotations":           accessTokenScopeRule("ops:write"),
	"POST /api/fingerprints/admin/batches/lifecycle":         accessTokenScopeRule("ops:write"),
	"POST /api/fingerprints/admin/batches/:batch_id/discard": accessTokenScopeRule("ops:write"),
	"GET /api/fingerprints/admin/evals/bundle":               accessTokenScopeRule("ops:read"),
	"POST /api/fingerprints/admin/evals/import":              accessTokenSessionRule,
	// Passive statistics and token framing (dp §11.2).
	"GET /api/fingerprints/admin/passive/summary":              accessTokenScopeRule("ops:read"),
	"GET /api/fingerprints/admin/passive/alarms":               accessTokenScopeRule("ops:read"),
	"GET /api/fingerprints/admin/passive/runtime":              accessTokenScopeRule("ops:read"),
	"GET /api/fingerprints/admin/references/:id/framing":       accessTokenScopeRule("ops:read"),
	"POST /api/fingerprints/admin/references/:id/framing/plan": accessTokenScopeRule("ops:write"),
	"POST /api/fingerprints/admin/references/:id/framing":      accessTokenScopeRule("ops:write"),
	// End-to-end audits and audit accounts (dx §4.2).
	"GET /api/fingerprints/admin/e2e":                        accessTokenScopeRule("ops:read"),
	"GET /api/fingerprints/admin/audit-accounts":             accessTokenScopeRule("ops:read"),
	"POST /api/fingerprints/admin/audit-accounts":            accessTokenScopeRule("ops:write"),
	"POST /api/fingerprints/admin/audit-accounts/:id/rotate": accessTokenScopeRule("ops:write"),
	"POST /api/fingerprints/admin/audit-accounts/:id/retire": accessTokenScopeRule("ops:write"),
	"POST /api/fingerprints/admin/audit-accounts/:id/check":  accessTokenScopeRule("ops:write"),
	// Audit runner (dr §18). The LINEUP batch review returns and alters
	// decrypted secret sessions, so it refuses every access token.
	"GET /api/fingerprints/admin/audit-targets":                          accessTokenScopeRule("ops:read"),
	"POST /api/fingerprints/admin/audit-targets":                         accessTokenScopeRule("ops:write"),
	"PUT /api/fingerprints/admin/audit-targets/:id":                      accessTokenScopeRule("ops:write"),
	"DELETE /api/fingerprints/admin/audit-targets/:id":                   accessTokenScopeRule("ops:write"),
	"POST /api/fingerprints/admin/audit-targets/:id/audit":               accessTokenScopeRule("ops:write"),
	"POST /api/fingerprints/admin/audit-targets/:id/confirm":             accessTokenScopeRule("ops:write"),
	"POST /api/fingerprints/admin/audit-targets/:id/channel-diagnosis":   accessTokenScopeRule("ops:write"),
	"GET /api/fingerprints/admin/audit-targets/:id/channels":             accessTokenScopeRule("ops:read"),
	"GET /api/fingerprints/admin/target-suggestions":                     accessTokenScopeRule("ops:read"),
	"POST /api/fingerprints/admin/runs/:id/cancel":                       accessTokenScopeRule("ops:write"),
	"GET /api/fingerprints/admin/runs/:id/requests":                      accessTokenScopeRule("ops:read"),
	"GET /api/fingerprints/admin/model-status":                           accessTokenScopeRule("ops:read"),
	"GET /api/fingerprints/admin/incidents":                              accessTokenScopeRule("ops:read"),
	"GET /api/fingerprints/admin/incidents/:id":                          accessTokenScopeRule("ops:read"),
	"POST /api/fingerprints/admin/incidents/:id/actions":                 accessTokenScopeRule("ops:write"),
	"POST /api/fingerprints/admin/incidents/:id/resolve":                 accessTokenScopeRule("ops:write"),
	"GET /api/fingerprints/admin/budget":                                 accessTokenScopeRule("ops:read"),
	"POST /api/fingerprints/admin/baselines/:id/drift":                   accessTokenScopeRule("ops:write"),
	"POST /api/fingerprints/admin/baselines/:id/derive-fc-empty-invalid": accessTokenScopeRule("ops:write"),
	"POST /api/fingerprints/admin/references/:id/lineup-pool/plan":       accessTokenScopeRule("ops:write"),
	"POST /api/fingerprints/admin/references/:id/lineup-pool":            accessTokenScopeRule("ops:write"),
	"GET /api/fingerprints/admin/batches/:batch_id/review":               accessTokenSessionRule,
	"POST /api/fingerprints/admin/batches/:batch_id/review":              accessTokenSessionRule,
	// Filler corpora: the spot check returns item text, so only a root
	// browser session may read or decide it.
	"POST /api/fingerprints/admin/references/:id/filler-pool/plan": accessTokenScopeRule("ops:write"),
	"POST /api/fingerprints/admin/references/:id/filler-pool":      accessTokenScopeRule("ops:write"),
	"GET /api/fingerprints/admin/fillers":                          accessTokenScopeRule("ops:read"),
	"GET /api/fingerprints/admin/fillers/:corpus_id/review":        accessTokenSessionRule,
	"POST /api/fingerprints/admin/fillers/:corpus_id/review":       accessTokenSessionRule,
	"POST /api/fingerprints/admin/fillers/:corpus_id/retire":       accessTokenScopeRule("ops:write"),
	// System overview (ds §4.1).
	"GET /api/fingerprints/admin/status": accessTokenScopeRule("ops:read"),
	// Simpler setup and quick checks (controller/fingerprint_easy.go).
	"GET /api/fingerprints/admin/vendor-keys":                 accessTokenScopeRule("ops:read"),
	"PUT /api/fingerprints/admin/vendor-keys/:source":         accessTokenScopeRule("ops:write"),
	"DELETE /api/fingerprints/admin/vendor-keys/:source":      accessTokenScopeRule("ops:write"),
	"POST /api/fingerprints/admin/vendor-keys/:source/check":  accessTokenScopeRule("ops:write"),
	"GET /api/fingerprints/admin/site-models":                 accessTokenScopeRule("ops:read"),
	"POST /api/fingerprints/admin/audit-targets/bulk":         accessTokenScopeRule("ops:write"),
	"POST /api/fingerprints/admin/audit-targets/bulk-update":  accessTokenScopeRule("ops:write"),
	"POST /api/fingerprints/admin/audit-targets/enable-ready": accessTokenScopeRule("ops:write"),
	"GET /api/fingerprints/admin/catalog/models":              accessTokenScopeRule("ops:read"),
	"POST /api/fingerprints/admin/quick-setup/propose":        accessTokenScopeRule("ops:write"),
	"POST /api/fingerprints/admin/quick-setup/apply":          accessTokenScopeRule("ops:write"),
	"POST /api/fingerprints/admin/quick-setup/register":       accessTokenScopeRule("ops:write"),
	"GET /api/fingerprints/admin/registration-queue":          accessTokenScopeRule("ops:read"),
	"DELETE /api/fingerprints/admin/registration-queue/:id":   accessTokenScopeRule("ops:write"),
	"GET /api/fingerprints/admin/setup":                       accessTokenScopeRule("ops:read"),
	"GET /api/fingerprints/admin/quick-checks":                accessTokenScopeRule("ops:read"),
	"GET /api/fingerprints/admin/quick-checks/latest":         accessTokenScopeRule("ops:read"),
	"GET /api/fingerprints/admin/quick-checks/:id":            accessTokenScopeRule("ops:read"),
	"POST /api/fingerprints/admin/quick-checks/estimate":      accessTokenScopeRule("ops:write"),
	"POST /api/fingerprints/admin/quick-checks":               accessTokenScopeRule("ops:write"),
	"POST /api/fingerprints/admin/quick-checks/:id/cancel":    accessTokenScopeRule("ops:write"),

	// router/api-router.go: /api/fingerprints/log (dt §9.1). These rules
	// apply only while the log is not public: FingerprintPublicLog then
	// falls back to RootAuth.
	"GET /api/fingerprints/log/checkpoint":        accessTokenScopeRule("ops:read"),
	"GET /api/fingerprints/log/checkpoints":       accessTokenScopeRule("ops:read"),
	"GET /api/fingerprints/log/checkpoints/:size": accessTokenScopeRule("ops:read"),
	"GET /api/fingerprints/log/entries":           accessTokenScopeRule("ops:read"),
	"GET /api/fingerprints/log/entries/:index":    accessTokenScopeRule("ops:read"),
	"GET /api/fingerprints/log/proof/inclusion":   accessTokenScopeRule("ops:read"),
	"GET /api/fingerprints/log/proof/consistency": accessTokenScopeRule("ops:read"),
	"GET /api/fingerprints/log/anchors":           accessTokenScopeRule("ops:read"),
	"GET /api/fingerprints/log/anchors/:id/ots":   accessTokenScopeRule("ops:read"),
	"GET /api/fingerprints/log/pubkeys":           accessTokenScopeRule("ops:read"),
	// The model status summary (FingerprintPublicStatus): signed-in users
	// while the page is open to them, root otherwise; read like the
	// caller's own model list.
	"GET /api/fingerprints/models": accessTokenScopeRule("profile:read"),

	// router/api-router.go: /api/plugin/task
	"GET /api/plugin/task":                           accessTokenScopeRule("plugin:read"),
	"POST /api/plugin/task":                          accessTokenScopeRule("plugin:write"),
	"PUT /api/plugin/task":                           accessTokenScopeRule("plugin:write"),
	"GET /api/plugin/task/runtime/status":            accessTokenScopeRule("plugin:read"),
	"GET /api/plugin/task/marketplace/sources":       accessTokenScopeRule("plugin:read"),
	"PUT /api/plugin/task/marketplace/sources":       accessTokenScopeRule("plugin:write"),
	"GET /api/plugin/task/:key":                      accessTokenScopeRule("plugin:read"),
	"GET /api/plugin/task/:key/icon":                 accessTokenScopeRule("plugin:read"),
	"GET /api/plugin/task/:key/versions":             accessTokenScopeRule("plugin:read"),
	"POST /api/plugin/task/:key/activate":            accessTokenScopeRule("plugin:write"),
	"POST /api/plugin/task/:key/status":              accessTokenScopeRule("plugin:write"),
	"POST /api/plugin/task/:key/dryrun":              accessTokenScopeRule("plugin:write"),
	"DELETE /api/plugin/task/:key/versions/:version": accessTokenScopeRule("plugin:write"),
	// router/api-router.go: /api/request_plugin
	"PUT /api/request_plugin/instances": accessTokenScopeRule("plugin:write"),
	"POST /api/request_plugin/dry_run":  accessTokenScopeRule("plugin:write"),

	// router/channel-router.go: the key route is RootAuth, not Casbin-guarded.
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
	permissionRouteRulesMu sync.RWMutex
	permissionRouteRules   = map[string]accessTokenRouteRule{}
)

// DeclareAccessTokenPermissionRoute records that the Casbin permission guarding
// a route is also the token scope it requires. It runs while routes are
// registered and panics on conflicting declarations.
func DeclareAccessTokenPermissionRoute(method, fullPath string, permission authz.Permission) {
	key := method + " " + fullPath
	rule := accessTokenScopeRule(service.AccessTokenScopeOf(permission))
	if _, ok := accessTokenRouteRules[key]; ok {
		panic(fmt.Sprintf("access token route %s is declared twice", key))
	}
	permissionRouteRulesMu.Lock()
	defer permissionRouteRulesMu.Unlock()
	if existing, ok := permissionRouteRules[key]; ok && existing != rule {
		panic(fmt.Sprintf("access token route %s is declared with %s and %s", key, existing.scope, rule.scope))
	}
	permissionRouteRules[key] = rule
}

// AccessTokenRouteRule returns the rule for "METHOD /full/path".
func AccessTokenRouteRule(key string) (accessTokenRouteRule, bool) {
	if rule, ok := accessTokenRouteRules[key]; ok {
		return rule, true
	}
	permissionRouteRulesMu.RLock()
	defer permissionRouteRulesMu.RUnlock()
	rule, ok := permissionRouteRules[key]
	return rule, ok
}

// AccessTokenRouteRuleKeys lists every declared route key, sorted.
func AccessTokenRouteRuleKeys() []string {
	permissionRouteRulesMu.RLock()
	keys := slices.Collect(maps.Keys(permissionRouteRules))
	permissionRouteRulesMu.RUnlock()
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
