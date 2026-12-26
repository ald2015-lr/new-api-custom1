package authz

import (
	"cmp"
	"maps"
	"slices"

	"github.com/QuantumNous/new-api/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// seedBuiltInRoles stores the built-in roles as this build defines them, and
// reports whether they were different. Usually one read shows that they are not.
func seedBuiltInRoles(db *gorm.DB) (changed bool, err error) {
	keys := make([]string, len(builtInRoles))
	for i, spec := range builtInRoles {
		keys[i] = spec.Key
	}
	var rows []model.AuthzRole
	if err := db.Where(map[string]any{"key": keys}).Find(&rows).Error; err != nil {
		return false, err
	}
	stored := make(map[string]model.AuthzRole, len(rows))
	for _, row := range rows {
		stored[row.Key] = row
	}
	for _, spec := range builtInRoles {
		role := model.AuthzRole{
			Key:         spec.Key,
			Name:        spec.Name,
			Description: spec.Description,
			BuiltIn:     spec.BuiltIn,
			Enabled:     true,
			Sort:        spec.Sort,
		}
		current := stored[spec.Key]
		current.Id, current.CreatedAt, current.UpdatedAt = 0, 0, 0
		if current == role {
			continue
		}
		if err := db.Clauses(clause.OnConflict{
			Columns: []clause.Column{{Name: "key"}},
			DoUpdates: clause.AssignmentColumns([]string{
				"name",
				"description",
				"built_in",
				"enabled",
				"sort",
			}),
		}).Create(&role).Error; err != nil {
			return changed, err
		}
		changed = true
	}
	return changed, nil
}

// seedBuiltInPolicies stores the permissions of the built-in roles as this
// build defines them, and reports whether they were different. It writes only
// the rows that differ, in one transaction: another node that reads the
// policy meanwhile must not find the administrators without permissions.
func seedBuiltInPolicies(db *gorm.DB) (changed bool, err error) {
	var subjects []string
	missing := map[model.CasbinRule]bool{}
	for _, spec := range builtInRoles {
		subjects = append(subjects, RoleSubject(spec.Key))
		if spec.Superuser {
			continue
		}
		for _, permission := range PermissionsForRole(spec.Key) {
			missing[newRule("p", []string{RoleSubject(spec.Key), permission.Resource, permission.Action, EffectAllow})] = true
		}
	}
	// Scoped legacy rules must survive the seeding so the adapter can retain
	// their restrictions instead of replacing them with global grants.
	var stored []model.CasbinRule
	if err := db.Where("ptype = ? AND v0 IN ?", "p", subjects).
		Where("(v4 = ? OR v4 IS NULL) AND (v5 = ? OR v5 IS NULL)", "", "").Find(&stored).Error; err != nil {
		return false, err
	}
	var obsolete []uint
	for _, rule := range stored {
		id := rule.Id
		rule.Id = 0
		if !missing[rule] {
			obsolete = append(obsolete, id)
		}
		delete(missing, rule)
	}
	if len(obsolete) == 0 && len(missing) == 0 {
		return false, nil
	}
	return true, db.Transaction(func(tx *gorm.DB) error {
		if len(obsolete) > 0 {
			if err := tx.Where("id IN ?", obsolete).Delete(&model.CasbinRule{}).Error; err != nil {
				return err
			}
		}
		if len(missing) == 0 {
			return nil
		}
		rules := slices.SortedFunc(maps.Keys(missing), func(a, b model.CasbinRule) int {
			return cmp.Or(cmp.Compare(a.V0, b.V0), cmp.Compare(a.V1, b.V1), cmp.Compare(a.V2, b.V2))
		})
		return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&rules).Error
	})
}
