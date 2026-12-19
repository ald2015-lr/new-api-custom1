package router

import (
	"net/http"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The plugin options and request processing instances are read by channel
// editors (task_plugin.bind, an admin default root can turn off) and by the
// Request processing page (plugin:read): either permission opens them, so
// an admin root left on Plugins but took Bind task plugins from still sees
// the page whose instances they may change.
func TestPluginOptionReadsFollowBindOrPluginRead(t *testing.T) {
	db := setupRouterAuthzTest(t)
	engine := newAccessTokenScopeTestEngine(t)
	session := func(name string, permissions authz.PermissionsMap) string {
		token := routerSessionToken(t, db, name, common.RoleAdminUser)
		if permissions != nil {
			var id int
			require.NoError(t, db.Model(&model.User{}).Where("username = ?", name).Select("id").Scan(&id).Error)
			require.NoError(t, authz.SetUserPermissions(id, permissions))
		}
		return token
	}
	noBind := authz.PermissionsMap{authz.ResourceTaskPlugin: {authz.ActionBind: false}}
	noPluginRead := authz.PermissionsMap{authz.ResourcePlugin: {authz.ActionRead: false}}
	neither := authz.PermissionsMap{authz.ResourceTaskPlugin: {authz.ActionBind: false}, authz.ResourcePlugin: {authz.ActionRead: false}}
	callers := []struct {
		name  string
		token string
		want  int
	}{
		{"admin", session("plugin-reads-admin", nil), http.StatusOK},
		{"admin without bind", session("plugin-reads-no-bind", noBind), http.StatusOK},
		{"admin without plugin read", session("plugin-reads-no-plugin", noPluginRead), http.StatusOK},
		{"admin without bind and plugin read", session("plugin-reads-neither", neither), http.StatusForbidden},
		{"root", routerSessionToken(t, db, "plugin-reads-root", common.RoleRootUser), http.StatusOK},
	}

	for _, path := range []string{"/api/task_plugin_options", "/api/request_plugin/instances"} {
		for _, caller := range callers {
			response := routerRequest(engine, http.MethodGet, path, caller.token)
			assert.Equal(t, caller.want, response.Code, "%s %s: %s", path, caller.name, response.Body.String())
		}
	}
}
