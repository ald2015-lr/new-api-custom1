package authz

import (
	"slices"

	"github.com/QuantumNous/new-api/common"
	"github.com/casbin/casbin/v2"
)

// Can reports whether the subject may perform the permission. A superuser role
// short-circuits to allow. A deputy admin is refused every action of a recharge
// resource, whatever overrides exist. Otherwise a per-user override wins, then
// the union of the subject's role baselines applies.
func Can(userID int, systemRole int, permission Permission) bool {
	return newSubjectDecision(userID, systemRole).allows(permission)
}

// Capabilities returns the full resource/action matrix the subject is allowed.
// The deputy assignment is read at most once for the whole matrix.
func Capabilities(userID int, systemRole int) PermissionsMap {
	decision := newSubjectDecision(userID, systemRole)
	result := make(PermissionsMap, len(registry))
	for _, resource := range registry {
		actions := make(map[string]bool, len(resource.Actions))
		for _, action := range resource.Actions {
			actions[action.Action] = decision.allows(Permission{
				Resource: resource.Resource,
				Action:   action.Action,
			})
		}
		result[resource.Resource] = actions
	}
	return result
}

// subjectDecision decides permissions for one subject. It reads the deputy
// assignment from the database on its first recharge decision only, so one
// decision must not outlive the request that made it.
type subjectDecision struct {
	userID       int
	roles        []string
	deputyRead   bool
	deputy       bool
	deputyFailed bool
}

func newSubjectDecision(userID int, systemRole int) *subjectDecision {
	return &subjectDecision{userID: userID, roles: resolveSubjectRoles(userID, systemRole)}
}

func (d *subjectDecision) allows(permission Permission) bool {
	if len(d.roles) == 0 {
		return false
	}
	if slices.ContainsFunc(d.roles, isSuperuserRole) {
		return true
	}
	if !isKnownPermission(permission) {
		return false
	}

	e := currentEnforcer()
	if e == nil {
		return false
	}
	// The deputy assignment is read from the database, not from the policy
	// snapshot, so it applies on every node without waiting for a reload.
	if isRechargeResource(permission.Resource) && d.isDeputyOrUnknown() {
		return false
	}
	if effect, ok := explicitSubjectEffect(e, UserSubject(d.userID), permission); ok {
		return effect == EffectAllow
	}
	for _, role := range d.roles {
		if roleBaselineAllows(e, role, permission) {
			return true
		}
	}
	return false
}

// isDeputyOrUnknown reports a deputy admin, and fails closed when the
// assignment cannot be read.
func (d *subjectDecision) isDeputyOrUnknown() bool {
	if !d.deputyRead {
		d.deputyRead = true
		deputy, err := IsDeputy(d.userID)
		if err != nil {
			common.SysError(common.LogText("failed to read the deputy admin assignment of user %d: %s", d.userID, err.Error()))
			d.deputyFailed = true
		}
		d.deputy = deputy
	}
	return d.deputy || d.deputyFailed
}

// roleBaselineAllows needs both the stored role row and the running build's
// DefaultRoles (roleHasDefault).
func roleBaselineAllows(e *casbin.SyncedEnforcer, roleKey string, permission Permission) bool {
	if !roleHasDefault(roleKey, permission) {
		return false
	}
	effect, ok := explicitSubjectEffect(e, RoleSubject(roleKey), permission)
	return ok && effect == EffectAllow
}

func explicitSubjectEffect(e *casbin.SyncedEnforcer, subject string, permission Permission) (string, bool) {
	policies, err := e.GetFilteredPolicy(0, subject, permission.Resource, permission.Action)
	if err != nil {
		return "", false
	}
	hasAllow := false
	for _, policy := range policies {
		switch policyEffect(policy) {
		case EffectDeny:
			return EffectDeny, true
		case EffectAllow:
			hasAllow = true
		}
	}
	if hasAllow {
		return EffectAllow, true
	}
	return "", false
}

func policyEffect(policy []string) string {
	if len(policy) < 4 || policy[3] == "" {
		return EffectAllow
	}
	return policy[3]
}
