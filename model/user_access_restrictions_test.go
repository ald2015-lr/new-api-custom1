package model

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The web console's matcher (web/src/features/users/lib/access-restrictions.ts)
// runs the same table; keep both copies identical.
func TestMatchDeniedModelSharedVectors(t *testing.T) {
	for i, tc := range []struct {
		rules []string
		model string
		want  string // "" when no rule matches
	}{
		{[]string{"claude"}, "claude-3-5-sonnet-20241022", "claude"},
		{[]string{"claude"}, "anthropic/claude-3-opus", "claude"},
		{[]string{"claude"}, "us.anthropic.claude-sonnet-4", "claude"},
		{[]string{"claude"}, "Claude-Opus-4", "claude"},
		{[]string{"CLAUDE"}, "claude-3-haiku", "CLAUDE"},
		{[]string{"claude"}, "gpt-4o", ""},
		{[]string{"gpt-4o"}, "gpt-4o", "gpt-4o"},
		{[]string{"gpt-4o"}, "gpt-4o-mini", "gpt-4o"},
		{[]string{"gpt-4*"}, "gpt-4o", "gpt-4*"},
		{[]string{"gpt-4*"}, "GPT-4-Turbo", "gpt-4*"},
		{[]string{"gpt-4*"}, "chatgpt-4o-latest", ""},
		{[]string{"gpt*"}, "openai/gpt-4o", ""},
		{[]string{"*-thinking"}, "claude-3-7-sonnet-thinking", "*-thinking"},
		{[]string{"*-thinking"}, "claude-3-7-sonnet-thinking-high", ""},
		{[]string{"claude*sonnet*"}, "claude-3-5-sonnet-20241022", "claude*sonnet*"},
		{[]string{"claude*sonnet*"}, "claude-3-opus", ""},
		{[]string{"gemini-*-pro"}, "gemini-2.5-pro", "gemini-*-pro"},
		{[]string{"gemini-*-pro"}, "gemini-2.5-pro-preview", ""},
		{[]string{"*/claude*"}, "anthropic/claude-3-opus", "*/claude*"},
		{[]string{"a*b"}, "ab", "a*b"},
		{[]string{"a*b"}, "acb", "a*b"},
		{[]string{"a*b"}, "abc", ""},
		{[]string{"*"}, "gpt-4o", "*"},
		{[]string{"**"}, "x", "**"},
		{[]string{"*"}, "", ""},
		{[]string{"claude"}, "", ""},
		{[]string{""}, "gpt-4o", ""},
		{[]string{"", "gpt"}, "gpt-4o", "gpt"},
		{[]string{"gpt-4*", "claude"}, "claude-3", "claude"},
		{[]string{"claude", "claude-3*"}, "claude-3", "claude"},
		{[]string{"gpt-4?"}, "gpt-4o", ""},
		{[]string{"gpt-4?"}, "gpt-4?", "gpt-4?"},
		{[]string{"[a]"}, "x[a]y", "[a]"},
		{[]string{"通义"}, "通义千问-max", "通义"},
		{[]string{"Ä"}, "ä-model", ""},
		{[]string{"Qwen*MAX"}, "qwen2.5-max", "Qwen*MAX"},
		{[]string{"*sonnet"}, "claude-3-5-sonnet-20241022", ""},
		{[]string{"*sonnet*"}, "claude-3-5-sonnet-20241022", "*sonnet*"},
		{[]string{}, "gpt-4o", ""},
	} {
		rule, denied := MatchDeniedModel(tc.rules, tc.model)
		assert.Equal(t, tc.want, rule, "vector %d: %q %q", i+1, tc.rules, tc.model)
		assert.Equal(t, tc.want != "", denied, "vector %d", i+1)
	}
}

// A stored value only server code wrote reads back as is; anything else
// denies every model (fail closed), and the lists are never nil, so the admin
// view always carries arrays.
func TestParseUserAccessRestrictions(t *testing.T) {
	denyAll := UserAccessRestrictions{DeniedGroups: []string{}, DeniedModels: []string{"*"}}
	none := UserAccessRestrictions{DeniedGroups: []string{}, DeniedModels: []string{}}
	for _, tc := range []struct {
		raw  string
		want UserAccessRestrictions
	}{
		{"", none},
		{"null", none},
		{`{}`, none},
		{`{"denied_groups":null,"denied_models":null}`, none},
		{`{"denied_groups":["vip"],"denied_models":["claude","gpt-4*"],"future":1}`, UserAccessRestrictions{DeniedGroups: []string{"vip"}, DeniedModels: []string{"claude", "gpt-4*"}}},
		{`{"denied_groups":["vip"]`, denyAll},
		{`not json`, denyAll},
		{`["claude"]`, denyAll},
		{`{"denied_models":"claude"}`, denyAll},
		{`{"denied_groups":[1]}`, denyAll},
	} {
		assert.Equal(t, tc.want, ParseUserAccessRestrictions(7, tc.raw), tc.raw)
	}
}

// The own group is always allowed, also when a later group change (an
// administrator's edit or a subscription) put the user into a denied group.
func TestUserBaseAccessRestrictionsAllowTheOwnGroup(t *testing.T) {
	user := UserBase{Id: 7, Group: "vip", AccessRestrictions: `{"denied_groups":["svip","vip"],"denied_models":["claude"]}`}
	restrictions := user.GetAccessRestrictions()
	assert.Equal(t, []string{"svip"}, restrictions.DeniedGroups)
	assert.Equal(t, []string{"claude"}, restrictions.DeniedModels)
	assert.True(t, restrictions.DeniesGroup("svip"))
	assert.False(t, restrictions.DeniesGroup("vip"))
	assert.False(t, restrictions.DeniesGroup(""))

	stored := User{Id: 7, Group: "svip", AccessRestrictions: user.AccessRestrictions}
	assert.Equal(t, []string{"vip"}, stored.ToBaseUser().GetAccessRestrictions().DeniedGroups)
}

// Every user save except UpdateUserAccessRestrictionsWithTx omits the column,
// so a flow that saves a user it loaded earlier (ManageUser, the affiliate
// code, email binding) cannot write back an older value over an
// administrator's save.
func TestUserUpdateKeepsAccessRestrictionsSavedMeanwhile(t *testing.T) {
	truncateTables(t)
	user := User{Username: "restricted-update", Password: "password", Role: 1, Status: 1, Group: "default", AuthVersion: 1,
		AffCode: "restricted-update", AccessRestrictions: `{"denied_groups":[],"denied_models":["claude"]}`}
	require.NoError(t, DB.Create(&user).Error)
	for _, saved := range []string{`{"denied_groups":[],"denied_models":["gpt-4*"]}`, ""} {
		stale, err := GetUserById(user.Id, true)
		require.NoError(t, err)
		require.NoError(t, UpdateUserAccessRestrictionsWithTx(DB, user.Id, saved))
		stale.DisplayName = "renamed " + saved
		require.NoError(t, stale.Update(false))

		reloaded, err := GetUserById(user.Id, false)
		require.NoError(t, err)
		assert.Equal(t, "renamed "+saved, reloaded.DisplayName)
		assert.Equal(t, saved, reloaded.AccessRestrictions)
		assert.Equal(t, saved, stale.AccessRestrictions, "Update reloads the stored value")
		require.NoError(t, UpdateUserAccessRestrictionsWithTx(DB, user.Id, user.AccessRestrictions))
	}
}
