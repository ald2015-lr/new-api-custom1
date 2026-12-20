package model

import (
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"

	"gorm.io/gorm"
)

// UserAccessRestrictions are the groups and model rules an administrator
// denied one user, stored as JSON in users.access_restrictions. They only
// narrow what the user may relay; console pages are not restricted.
type UserAccessRestrictions struct {
	DeniedGroups []string `json:"denied_groups"`
	DeniedModels []string `json:"denied_models"`
}

// ParseUserAccessRestrictions reads the stored value. An empty value or JSON
// null means no restrictions. Only validated server code writes the column, so
// a value that is not valid JSON of the right shape fails closed: every model
// is denied until an administrator saves the restrictions again. The returned
// lists are never nil.
func ParseUserAccessRestrictions(userId int, raw string) UserAccessRestrictions {
	restrictions := UserAccessRestrictions{DeniedGroups: []string{}, DeniedModels: []string{}}
	if strings.TrimSpace(raw) == "" {
		return restrictions
	}
	var stored *UserAccessRestrictions
	if err := common.UnmarshalJsonStr(raw, &stored); err != nil {
		common.SysError(common.LogText("access restrictions of user %d are not valid JSON; every model is denied until an administrator saves them again: %v", userId, err))
		restrictions.DeniedModels = []string{"*"}
		return restrictions
	}
	if stored == nil {
		return restrictions
	}
	if stored.DeniedGroups != nil {
		restrictions.DeniedGroups = stored.DeniedGroups
	}
	if stored.DeniedModels != nil {
		restrictions.DeniedModels = stored.DeniedModels
	}
	return restrictions
}

func (r UserAccessRestrictions) IsEmpty() bool {
	return len(r.DeniedGroups) == 0 && len(r.DeniedModels) == 0
}

// DeniesGroup reports whether group is one of the denied groups. Effective
// restrictions (UserBase.GetAccessRestrictions) never list the user's own group.
func (r UserAccessRestrictions) DeniesGroup(group string) bool {
	return group != "" && slices.Contains(r.DeniedGroups, group)
}

// DeniedModelRuleKey is the form in which model rules and model names are
// compared: only ASCII A-Z are folded to lower case, so the web console's copy
// of the matcher gives the same result for every name.
func DeniedModelRuleKey(value string) string {
	folded := []byte(value)
	changed := false
	for i, b := range folded {
		if b >= 'A' && b <= 'Z' {
			folded[i] = b + ('a' - 'A')
			changed = true
		}
	}
	if !changed {
		return value
	}
	return string(folded)
}

// MatchDeniedModel returns the first rule, in list order, that denies
// modelName. A rule without "*" denies every name that contains it; a rule
// with "*" must match the whole name, "*" matching any sequence and every other
// character being literal. Empty rules are skipped and an empty name is never
// denied. web/src/features/users/lib/access-restrictions.ts has the same
// matcher, and both run the same test vectors.
func MatchDeniedModel(rules []string, modelName string) (string, bool) {
	if modelName == "" {
		return "", false
	}
	name := DeniedModelRuleKey(modelName)
	for _, rule := range rules {
		pattern := DeniedModelRuleKey(rule)
		if pattern == "" {
			continue
		}
		if strings.Contains(pattern, "*") {
			if matchWholeNameWildcard(pattern, name) {
				return rule, true
			}
			continue
		}
		if strings.Contains(name, pattern) {
			return rule, true
		}
	}
	return "", false
}

// matchWholeNameWildcard is the iterative glob of the model rules, run on
// bytes: "*" matches any sequence, including the empty one and "/".
func matchWholeNameWildcard(pattern, name string) bool {
	p, n, star, mark := 0, 0, -1, 0
	for n < len(name) {
		switch {
		case p < len(pattern) && pattern[p] == '*':
			star, mark = p, n
			p++
		case p < len(pattern) && pattern[p] == name[n]:
			p++
			n++
		case star >= 0:
			p = star + 1
			mark++
			n = mark
		default:
			return false
		}
	}
	for p < len(pattern) && pattern[p] == '*' {
		p++
	}
	return p == len(pattern)
}

// GetAccessRestrictions returns the restrictions in effect: the user's own
// group is always allowed, so it is removed from the denied groups even when a
// later group change put the user into one of them.
func (user *UserBase) GetAccessRestrictions() UserAccessRestrictions {
	restrictions := ParseUserAccessRestrictions(user.Id, user.AccessRestrictions)
	restrictions.DeniedGroups = slices.DeleteFunc(restrictions.DeniedGroups, func(group string) bool {
		return group == user.Group
	})
	return restrictions
}

// UpdateUserAccessRestrictionsWithTx stores the encoded restrictions ("" for
// none). Every other user save omits the column, so only this write changes it.
func UpdateUserAccessRestrictionsWithTx(tx *gorm.DB, userId int, encoded string) error {
	return tx.Model(&User{}).Where("id = ?", userId).Update("access_restrictions", encoded).Error
}
