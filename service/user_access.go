package service

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
)

// Limits of the per-user usage restrictions an administrator can save.
const (
	maxDeniedGroups          = 50
	maxDeniedGroupNameLength = 64
	maxDeniedModelRules      = 100
	maxDeniedModelRuleLength = 128
	// maxAccessRestrictionsBytes keeps the stored JSON within a MySQL TEXT
	// column; common.Marshal HTML-escapes <, > and & into six bytes each.
	maxAccessRestrictionsBytes = 65535
)

// UserAccessRestrictionsFromContext returns the requester's effective
// restrictions stored by UserBase.WriteContext, or none for an anonymous
// request.
func UserAccessRestrictionsFromContext(c *gin.Context) model.UserAccessRestrictions {
	restrictions, _ := common.GetContextKeyType[model.UserAccessRestrictions](c, constant.ContextKeyUserAccessRestrictions)
	return restrictions
}

// UserDeniedModelRule returns the rule that denies modelName. Channel
// selection also accepts the matching and routing forms of a name (reasoning
// suffixes and "@" modifiers removed), so a name is denied when any of the
// three forms matches, the same forms the token model limit accepts.
func UserDeniedModelRule(restrictions model.UserAccessRestrictions, modelName string) (string, bool) {
	if len(restrictions.DeniedModels) == 0 || modelName == "" {
		return "", false
	}
	if rule, denied := model.MatchDeniedModel(restrictions.DeniedModels, modelName); denied {
		return rule, true
	}
	if formatted := ratio_setting.FormatMatchingModelName(modelName); formatted != modelName {
		if rule, denied := model.MatchDeniedModel(restrictions.DeniedModels, formatted); denied {
			return rule, true
		}
	}
	if routing := ratio_setting.RoutingMatchModelName(modelName); routing != modelName {
		return model.MatchDeniedModel(restrictions.DeniedModels, routing)
	}
	return "", false
}

// UserModelDenialMessage returns the localized refusal when the requester may
// not use modelName, or "" when the model is allowed or not named.
func UserModelDenialMessage(c *gin.Context, modelName string) string {
	if _, denied := UserDeniedModelRule(UserAccessRestrictionsFromContext(c), modelName); !denied {
		return ""
	}
	return i18n.T(c, i18n.MsgUserModelDenied, map[string]any{"Model": modelName})
}

// FilterUserDeniedModels keeps, in order, the models the restrictions allow.
func FilterUserDeniedModels(restrictions model.UserAccessRestrictions, models []string) []string {
	if len(restrictions.DeniedModels) == 0 {
		return models
	}
	allowed := make([]string, 0, len(models))
	for _, modelName := range models {
		if _, denied := UserDeniedModelRule(restrictions, modelName); !denied {
			allowed = append(allowed, modelName)
		}
	}
	return allowed
}

// NormalizeUserAccessRestrictions validates restrictions an administrator
// submitted for a user whose group, after the same update, is
// groupAfterUpdate. It returns the normalized restrictions and their stored
// form ("" when both lists are empty); the error is a *common.Message.
func NormalizeUserAccessRestrictions(input model.UserAccessRestrictions, groupAfterUpdate string) (model.UserAccessRestrictions, string, error) {
	normalized := model.UserAccessRestrictions{DeniedGroups: []string{}, DeniedModels: []string{}}
	for _, raw := range input.DeniedGroups {
		group := strings.TrimSpace(raw)
		if group == "" || normalized.DeniesGroup(group) {
			continue
		}
		switch {
		case utf8.RuneCountInString(group) > maxDeniedGroupNameLength:
			return normalized, "", common.NewMessage("A denied group name can be at most {{max}} characters", map[string]any{"max": maxDeniedGroupNameLength})
		case group == "auto":
			return normalized, "", common.NewMessage("The auto group cannot be denied")
		case !ratio_setting.ContainsGroupRatio(group):
			return normalized, "", common.NewMessage("Group {{group}} does not exist", map[string]any{"group": group})
		case group == groupAfterUpdate:
			return normalized, "", common.NewMessage("Group {{group}} is the user's own group and cannot be denied. Remove it from the denied groups, or give the user another group", map[string]any{"group": group})
		}
		normalized.DeniedGroups = append(normalized.DeniedGroups, group)
	}
	if len(normalized.DeniedGroups) > maxDeniedGroups {
		return normalized, "", common.NewMessage("At most {{max}} denied groups are allowed", map[string]any{"max": maxDeniedGroups})
	}

	seenRules := make(map[string]struct{}, len(input.DeniedModels))
	for _, raw := range input.DeniedModels {
		rule := strings.TrimSpace(raw)
		if rule == "" {
			continue
		}
		if strings.ContainsFunc(rule, func(r rune) bool { return unicode.In(r, unicode.Cc, unicode.Cf) }) {
			return normalized, "", common.NewMessage("Denied model rules cannot contain control or invisible characters")
		}
		if utf8.RuneCountInString(rule) > maxDeniedModelRuleLength {
			return normalized, "", common.NewMessage("A denied model rule can be at most {{max}} characters", map[string]any{"max": maxDeniedModelRuleLength})
		}
		key := model.DeniedModelRuleKey(rule)
		if _, seen := seenRules[key]; seen {
			continue
		}
		seenRules[key] = struct{}{}
		normalized.DeniedModels = append(normalized.DeniedModels, rule)
	}
	if len(normalized.DeniedModels) > maxDeniedModelRules {
		return normalized, "", common.NewMessage("At most {{max}} denied model rules are allowed", map[string]any{"max": maxDeniedModelRules})
	}

	if normalized.IsEmpty() {
		return normalized, "", nil
	}
	encoded, err := common.Marshal(normalized)
	if err != nil {
		return normalized, "", err
	}
	if len(encoded) > maxAccessRestrictionsBytes {
		return normalized, "", common.NewMessage("The usage restrictions are too long")
	}
	return normalized, string(encoded), nil
}
