package config

import (
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type testConfigWithMap struct {
	Modes map[string]string `json:"modes"`
	Exprs map[string]string `json:"exprs"`
	Name  string            `json:"name"`
}

func TestUpdateConfigFromMap_MapReplacement(t *testing.T) {
	cfg := &testConfigWithMap{
		Modes: map[string]string{
			"model-a": "tiered_expr",
			"model-b": "tiered_expr",
		},
		Exprs: map[string]string{
			"model-a": "p * 5 + c * 25",
			"model-b": "p * 10 + c * 50",
		},
		Name: "billing",
	}

	// Simulate removing model-a: new value only has model-b
	err := UpdateConfigFromMap(cfg, map[string]string{
		"modes": `{"model-b": "tiered_expr"}`,
		"exprs": `{"model-b": "p * 10 + c * 50"}`,
	})
	if err != nil {
		t.Fatalf("UpdateConfigFromMap failed: %v", err)
	}

	if _, ok := cfg.Modes["model-a"]; ok {
		t.Errorf("Modes still contains model-a after it was removed from the update; got %v", cfg.Modes)
	}
	if _, ok := cfg.Exprs["model-a"]; ok {
		t.Errorf("Exprs still contains model-a after it was removed from the update; got %v", cfg.Exprs)
	}

	if cfg.Modes["model-b"] != "tiered_expr" {
		t.Errorf("Modes[model-b] = %q, want %q", cfg.Modes["model-b"], "tiered_expr")
	}
	if cfg.Exprs["model-b"] != "p * 10 + c * 50" {
		t.Errorf("Exprs[model-b] = %q, want %q", cfg.Exprs["model-b"], "p * 10 + c * 50")
	}
}

func TestUpdateConfigFromMap_EmptyMapClearsAll(t *testing.T) {
	cfg := &testConfigWithMap{
		Modes: map[string]string{
			"model-a": "tiered_expr",
		},
		Exprs: map[string]string{
			"model-a": "p * 5 + c * 25",
		},
	}

	err := UpdateConfigFromMap(cfg, map[string]string{
		"modes": `{}`,
		"exprs": `{}`,
	})
	if err != nil {
		t.Fatalf("UpdateConfigFromMap failed: %v", err)
	}

	if len(cfg.Modes) != 0 {
		t.Errorf("Modes should be empty after updating with {}, got %v", cfg.Modes)
	}
	if len(cfg.Exprs) != 0 {
		t.Errorf("Exprs should be empty after updating with {}, got %v", cfg.Exprs)
	}
}

func TestUpdateConfigFromMap_ScalarFieldsUnchanged(t *testing.T) {
	cfg := &testConfigWithMap{
		Modes: map[string]string{"m": "v"},
		Name:  "old",
	}

	err := UpdateConfigFromMap(cfg, map[string]string{
		"name": "new",
	})
	if err != nil {
		t.Fatalf("UpdateConfigFromMap failed: %v", err)
	}

	if cfg.Name != "new" {
		t.Errorf("Name = %q, want %q", cfg.Name, "new")
	}
	// modes was not in configMap, should remain unchanged
	if cfg.Modes["m"] != "v" {
		t.Errorf("Modes should be unchanged, got %v", cfg.Modes)
	}
}

type testRule struct {
	Name     string         `json:"name"`
	Agents   []string       `json:"agents,omitempty"`
	Template map[string]any `json:"template,omitempty"`
	Strict   bool           `json:"strict"`
}

// selfLoadingList replaces its value itself, as the request plugin instances
// do under their lock, and notes which value it was asked to replace.
type selfLoadingList []string

var selfLoaded *selfLoadingList

func (list *selfLoadingList) UnmarshalJSON(data []byte) error {
	var decoded []string
	if err := common.Unmarshal(data, &decoded); err != nil {
		return err
	}
	selfLoaded, *list = list, decoded
	return nil
}

type testConfigWithSlices struct {
	Rules  []testRule      `json:"rules"`
	Ports  []string        `json:"ports"`
	Own    selfLoadingList `json:"own"`
	Policy testRule        `json:"policy"`
}

// A list is replaced as a whole or not at all: an entry does not keep the
// members of the one that was at its index, and a list that cannot be read
// leaves the one in force alone.
func TestUpdateConfigFromMap_SliceReplacement(t *testing.T) {
	first := testRule{Name: "first", Agents: []string{"cli"}, Template: map[string]any{"temperature": 0.0}, Strict: true}
	defaults := []testRule{first, {Name: "second"}}
	cfg := &testConfigWithSlices{Rules: defaults, Ports: []string{"80", "443"}, Own: selfLoadingList{"old"}}

	require.NoError(t, UpdateConfigFromMap(cfg, map[string]string{
		"rules": `[{"name":"second"}]`,
		"ports": `[3000]`,
		"own":   `["new"]`,
	}))
	assert.Equal(t, []testRule{{Name: "second"}}, cfg.Rules)
	assert.Equal(t, first, defaults[0], "the list in use before is not written to")
	assert.Equal(t, []string{"80", "443"}, cfg.Ports)
	assert.Equal(t, selfLoadingList{"new"}, cfg.Own)
	assert.Same(t, &cfg.Own, selfLoaded)

	require.NoError(t, UpdateConfigFromMap(cfg, map[string]string{"rules": `[]`, "ports": `["8080"]`}))
	assert.Empty(t, cfg.Rules)
	assert.Equal(t, []string{"8080"}, cfg.Ports)
}

// What the JSON of a struct leaves out is the default the setting was
// registered with, as after a restart, not the value in force: clearing a
// policy with {} takes effect at once. A value that cannot be read changes
// nothing, and the default is not written to.
func TestUpdateConfigFromMap_StructReplacement(t *testing.T) {
	registered := testRule{Name: "default", Agents: []string{"cli"}, Template: map[string]any{"temperature": 0.0}}
	cfg := &testConfigWithSlices{Policy: registered}
	manager := NewConfigManager()
	manager.Register("test", cfg)
	load := func(value string) testRule {
		require.NoError(t, manager.LoadFromDB(map[string]string{"test.policy": value}))
		return cfg.Policy
	}

	saved := load(`{"name":"saved","agents":["api","web"],"template":{"top_p":1},"strict":true}`)
	assert.Equal(t, "saved", saved.Name)
	assert.Equal(t, []string{"api", "web"}, saved.Agents)
	assert.True(t, saved.Strict)

	assert.Equal(t, saved, load(`{"name":"broken","strict":"yes"}`))
	assert.Equal(t, registered, load(`{}`))
	assert.Equal(t, testRule{Name: "changed", Agents: []string{"api"}, Template: registered.Template}, load(`{"name":"changed","agents":["api"]}`))
	assert.Equal(t, registered, load(`{}`))
	assert.Equal(t, []string{"api", "web"}, saved.Agents, "the value in use before is not written to")
}
