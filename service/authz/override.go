package authz

import (
	"fmt"
	"maps"
	"slices"
	"sort"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type overridePolicy struct {
	Resource string
	Action   string
	Effect   string
}

func SetUserPermissions(userID int, permissions PermissionsMap) error {
	e := currentEnforcer()
	if e == nil {
		return fmt.Errorf("authz enforcer is not initialized")
	}

	for resource, actions := range permissions {
		if !isKnownResource(resource) {
			continue
		}
		if _, err := e.RemoveFilteredPolicy(0, UserSubject(userID), resource); err != nil {
			return err
		}
		for _, policy := range userOverridePolicies(resource, actions) {
			if _, err := e.AddPolicy(UserSubject(userID), policy.Resource, policy.Action, policy.Effect); err != nil {
				return err
			}
		}
	}
	return nil
}

// SetUserPermissionsInTx stores the overrides of userID in tx. A deputy admin
// (also one assigned earlier in tx) keeps no row on a recharge resource: a
// granted recharge action is refused with a Message error, so the caller's
// transaction rolls back.
func SetUserPermissionsInTx(tx *gorm.DB, userID int, permissions PermissionsMap) error {
	if currentEnforcer() == nil {
		return fmt.Errorf("authz enforcer is not initialized")
	}
	deputy, err := deputyAssigned(tx, userID)
	if err != nil {
		return err
	}

	for resource, actions := range permissions {
		if !isKnownResource(resource) {
			continue
		}
		deputyRecharge := deputy && isRechargeResource(resource)
		if deputyRecharge && slices.Contains(slices.Collect(maps.Values(actions)), true) {
			return common.NewMessage("Deputy admins cannot hold recharge permissions")
		}
		if err := tx.Where("ptype = ? AND v0 = ? AND v1 = ?", "p", UserSubject(userID), resource).Delete(&model.CasbinRule{}).Error; err != nil {
			return err
		}
		if deputyRecharge {
			continue
		}
		policies := userOverridePolicies(resource, actions)
		if len(policies) == 0 {
			continue
		}
		rules := make([]model.CasbinRule, 0, len(policies))
		for _, policy := range policies {
			rules = append(rules, newRule("p", []string{UserSubject(userID), policy.Resource, policy.Action, policy.Effect}))
		}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&rules).Error; err != nil {
			return err
		}
	}
	return nil
}

func ClearUserPermissions(userID int) error {
	e := currentEnforcer()
	if e == nil {
		return fmt.Errorf("authz enforcer is not initialized")
	}

	for _, resource := range registry {
		if _, err := e.RemoveFilteredPolicy(0, UserSubject(userID), resource.Resource); err != nil {
			return err
		}
	}
	return nil
}

func ClearUserPermissionsInTx(tx *gorm.DB, userID int) error {
	for _, resource := range registry {
		if err := tx.Where("ptype = ? AND v0 = ? AND v1 = ?", "p", UserSubject(userID), resource.Resource).Delete(&model.CasbinRule{}).Error; err != nil {
			return err
		}
	}
	return nil
}

func ClearUserAuthorization(userID int) error {
	return ClearUserPermissions(userID)
}

// ClearUserAuthorizationInTx removes every override and the deputy admin
// assignment of userID.
func ClearUserAuthorizationInTx(tx *gorm.DB, userID int) error {
	if err := ClearUserPermissionsInTx(tx, userID); err != nil {
		return err
	}
	return UnassignDeputyInTx(tx, userID)
}

// ExplicitUserPermissions returns the effective permission matrix for the
// managed role plus any per-user overrides.
func ExplicitUserPermissions(userID int) PermissionsMap {
	return Capabilities(userID, common.RoleAdminUser)
}

// ExplicitUserOverrides returns only the per-user override entries.
func ExplicitUserOverrides(userID int) PermissionsMap {
	e := currentEnforcer()
	if e == nil {
		return PermissionsMap{}
	}

	result := PermissionsMap{}
	for _, resource := range registry {
		policies, err := e.GetFilteredPolicy(0, UserSubject(userID), resource.Resource)
		if err != nil {
			return PermissionsMap{}
		}
		actions := make(map[string]bool, len(policies))
		for _, policy := range policies {
			if len(policy) >= 3 && isKnownPermission(Permission{Resource: policy[1], Action: policy[2]}) {
				effect := policyEffect(policy)
				if effect == EffectAllow || effect == EffectDeny {
					actions[policy[2]] = effect == EffectAllow
				}
			}
		}
		if len(actions) > 0 {
			result[resource.Resource] = actions
		}
	}
	return result
}

// userOverridePolicies returns the override entries that differ from the managed
// role baseline of the running build (DefaultRoles); entries matching it are
// omitted. The stored role rows are not consulted: on a node whose master
// has not yet written a new baseline row (rolling upgrade), a default cell
// root turns off must still get a deny row, or the admin would hold it once
// the master reseeds.
func userOverridePolicies(resource string, actions map[string]bool) []overridePolicy {
	overrides := make([]overridePolicy, 0, len(actions))
	for _, action := range catalogActions(resource) {
		desired, ok := actions[action.Action]
		if !ok {
			continue
		}
		if desired == actionHasRole(action, managedRoleKey) {
			continue
		}
		effect := EffectDeny
		if desired {
			effect = EffectAllow
		}
		overrides = append(overrides, overridePolicy{
			Resource: resource,
			Action:   action.Action,
			Effect:   effect,
		})
	}
	sort.Slice(overrides, func(i, j int) bool {
		return overrides[i].Action < overrides[j].Action
	})
	return overrides
}
