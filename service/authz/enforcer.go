package authz

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/casbin/casbin/v2"
	casbinmodel "github.com/casbin/casbin/v2/model"
	"gorm.io/gorm"
)

var (
	enforcerMu sync.RWMutex
	enforcer   *casbin.SyncedEnforcer
	// policyDB is the database Init loaded the policy from. Deputy assignments
	// are read from it at decision time (deputy.go), not from the snapshot.
	policyDB *gorm.DB
	// policyReloadMu lets one reload run at a time: one that read the policy
	// earlier must not replace what a later one has loaded.
	policyReloadMu sync.Mutex
)

// policyReadTimeout bounds one read of the policy. The next reload tries again.
const policyReadTimeout = 30 * time.Second

const modelText = `
[request_definition]
r = sub, obj, act

[policy_definition]
p = sub, obj, act, eft

[policy_effect]
e = some(where (p.eft == allow))

[matchers]
m = r.sub == p.sub && r.obj == p.obj && r.act == p.act && p.eft == "allow"
`

func Init(db *gorm.DB) error {
	enforcerMu.Lock()
	policyDB = db
	enforcerMu.Unlock()

	if common.IsMasterNode {
		rolesChanged, err := seedBuiltInRoles(db)
		if err != nil {
			return err
		}
		policiesChanged, err := seedBuiltInPolicies(db)
		if err != nil {
			return err
		}
		builtInRolesChanged.Store(rolesChanged || policiesChanged)
	}

	m, err := casbinmodel.NewModelFromString(modelText)
	if err != nil {
		return err
	}
	e, err := casbin.NewSyncedEnforcer(m, newGormAdapter(db))
	if err != nil {
		return err
	}
	e.EnableAutoSave(true)

	enforcerMu.Lock()
	enforcer = e
	enforcerMu.Unlock()
	return nil
}

var builtInRolesChanged atomic.Bool

// BuiltInRolesChanged reports whether Init had to change the stored built-in
// roles or their permissions, so that the other nodes must load them.
func BuiltInRolesChanged() bool {
	return builtInRolesChanged.Load()
}

func currentEnforcer() *casbin.SyncedEnforcer {
	enforcerMu.RLock()
	defer enforcerMu.RUnlock()
	return enforcer
}

// ReloadPolicy loads the policy from the database. Permission checks go on with
// the previous one meanwhile: the enforcer replaces it only when the new one
// has arrived, and nobody waits for enforcerMu.
func ReloadPolicy() error {
	policyReloadMu.Lock()
	defer policyReloadMu.Unlock()
	e := currentEnforcer()
	if e == nil {
		return fmt.Errorf("authz enforcer is not initialized")
	}
	return e.LoadPolicy()
}

// StartPolicySync periodically reloads the authorization policy from the database.
// The enforcer keeps an in-memory snapshot, and permission changes are written
// straight to the DB (see SetUserPermissionsInTx) with only the local node's
// snapshot refreshed afterwards. Without this loop other instances in a
// multi-node deployment would keep serving stale permissions (including not
// honoring a revoked grant) until restart. Mirrors model.SyncOptions polling.
func StartPolicySync(frequency int) {
	if frequency <= 0 {
		return
	}
	for {
		time.Sleep(time.Duration(frequency) * time.Second)
		if err := ReloadPolicy(); err != nil {
			common.SysError(common.LogText("failed to reload authz policy: %s", err.Error()))
		}
	}
}
