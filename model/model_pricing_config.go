package model

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// PricingValues is one model's configuration, keyed by the existing option
// names. A missing key inherits the engine's default; an explicit zero is free.
type PricingValues map[string]any

type ModelPricingChange struct {
	ModelName       string        `json:"model_name"`
	ExpectedVersion string        `json:"expected_version"`
	Pricing         PricingValues `json:"pricing"`
	Reset           bool          `json:"reset,omitempty"`
}

type ModelPricingEntry struct {
	ModelPricingDescription
	OrdinaryChannelIDs []int                                `json:"ordinary_channel_ids"`
	OrdinaryPriced     bool                                 `json:"ordinary_priced"`
	PluginVariants     []ModelPricingPluginVariant          `json:"plugin_variants,omitempty"`
	ModelName          string                               `json:"model_name"`
	Version            string                               `json:"version"`
	Configured         PricingValues                        `json:"configured"`
	UsageSchema        map[string]jsplugin.UsageFieldSchema `json:"usage_schema,omitempty"`
}

type ModelPricingPluginVariant struct {
	ChannelIDs    []int                                `json:"channel_ids"`
	PriceSource   string                               `json:"price_source"`
	PriceModel    string                               `json:"price_model"`
	Issue         string                               `json:"issue,omitempty"`
	PluginKey     string                               `json:"plugin_key"`
	PluginName    string                               `json:"plugin_name"`
	Icon          string                               `json:"icon,omitempty"`
	UsageSchema   map[string]jsplugin.UsageFieldSchema `json:"usage_schema"`
	UsageExamples []jsplugin.UsageExample              `json:"usage_examples,omitempty"`
	Configured    string                               `json:"configured"`
	Effective     string                               `json:"effective"`
	Compatible    bool                                 `json:"compatible"`
	// Relay reports that the plugin also relays the model, so a model-level
	// price prices its tasks only per call or with u().
	Relay bool `json:"relay,omitempty"`
	Stale bool `json:"stale,omitempty"`
}

type ModelPricingSnapshot struct {
	Entries      []ModelPricingEntry   `json:"entries"`
	Options      map[string]string     `json:"options"`
	EmptyVersion string                `json:"empty_version"`
	Problems     []ModelPricingProblem `json:"problems,omitempty"`
}

// ModelPricingProblem reports stored prices that no node can use: a whole
// pricing row that is not a JSON object, or, with Models, the prices of these
// models in it. They stay stored as they are and do not keep other models from
// being saved.
type ModelPricingProblem struct {
	Key    string   `json:"key"`
	Models []string `json:"models,omitempty"`
	Error  string   `json:"error,omitempty"`
}

var ErrModelPricingConflict = errors.New("model pricing changed; reload before saving")

// Why a save refuses the change of one model.
const (
	ModelPricingRefusedConflict = "conflict" // saved by somebody else since expected_version was read
	ModelPricingRefusedInvalid  = "invalid"
	ModelPricingRefusedDamaged  = "damaged" // belongs in a stored row that is not a JSON object
)

type ModelPricingRefusal struct {
	ModelName string `json:"model_name"`
	Code      string `json:"code"`
	Message   string `json:"message"`
	// The console translates the message by these, when it has a key.
	MessageKey    string         `json:"message_key,omitempty"`
	MessageParams map[string]any `json:"message_params,omitempty"`
	err           error
}

// ModelPricingRefusedError lists every model a save refused. The save then
// stored nothing, the changes of the other models included.
type ModelPricingRefusedError struct {
	Models []ModelPricingRefusal
}

func (e *ModelPricingRefusedError) Error() string {
	messages := make([]string, len(e.Models))
	for i, model := range e.Models {
		messages[i] = model.Message
		if !strings.Contains(model.Message, model.ModelName) {
			messages[i] = fmt.Sprintf("model %s: %s", model.ModelName, model.Message)
		}
	}
	return strings.Join(messages, "; ")
}

func (e *ModelPricingRefusedError) Unwrap() []error {
	errs := make([]error, len(e.Models))
	for i, model := range e.Models {
		errs[i] = model.err
	}
	return errs
}

func (e *ModelPricingRefusedError) refuse(name, code string, err error) {
	refusal := ModelPricingRefusal{ModelName: name, Code: code, Message: err.Error(), err: err}
	var message *common.Message
	if errors.As(err, &message) {
		refusal.MessageKey, refusal.MessageParams = message.Key, message.Params
	}
	e.Models = append(e.Models, refusal)
}

// Lock order is stable across instances. Creating missing option rows inside
// the transaction also serializes the first write to an unconfigured database.
var modelPricingOptionKeys = []string{
	"AudioCompletionRatio", "AudioRatio", "CacheRatio", "CompletionRatio",
	"CreateCacheRatio", "ImageRatio", "ModelPrice", "ModelRatio",
	"billing_setting.billing_expr", "billing_setting.billing_mode", billing_setting.PluginBillingExprOption,
}

var modelPricingMutationMu sync.Mutex

// modelPricingSaveLimit is how long after its start a save of prices may still
// begin its COMMIT, the wait for the saves before it included. runSave limits
// only the wait for each answer. The console relies on this one: prices that
// are not stored SAVE_TIMEOUT_MS (web/src/features/model-pricing/api.ts) after
// it sent them will not be stored any more. Three attempts without an answer
// fit in, and so do hundreds of prices over a slow line.
const modelPricingSaveLimit = 50 * time.Second

func IsModelPricingOption(key string) bool {
	return slices.Contains(modelPricingOptionKeys, key)
}

func ModelPricingVersion(values PricingValues) string {
	encoded, _ := common.Marshal(values)
	return fmt.Sprintf("%x", sha256.Sum256(encoded))
}

func defaultPricingMaps() map[string]map[string]any {
	result := make(map[string]map[string]any, len(modelPricingOptionKeys))
	for _, key := range modelPricingOptionKeys {
		result[key] = make(map[string]any)
	}
	for key, values := range ratio_setting.GetDefaultPricingMaps() {
		for name, value := range values {
			result[key][name] = value
		}
	}
	return result
}

// storedModelPricing is what the pricing rows of the options table hold, by
// option key and then by model, or by plugin and model for the plugin prices.
type storedModelPricing struct {
	values map[string]map[string]any
	// invalid holds the values of a type the row cannot have. No node can use
	// them; they stay in the row until their model is saved.
	invalid map[string]map[string]any
	// damaged names the rows that are not a JSON object and why. A save leaves
	// such a row alone, unless it replaces the whole row.
	damaged map[string]error
	// missing rows have the default values.
	missing []string
	// duplicated rows exist only in a table that has lost its primary key.
	duplicated []string
	// notify makes a save add its sync task although no price changed, for a
	// transaction that also writes other rows.
	notify bool
}

// modelPricingRowsCondition has no arguments: in a save the database then
// answers it in one round trip, whatever the driver does with arguments.
func modelPricingRowsCondition() string {
	return commonKeyCol + " IN ('" + strings.Join(modelPricingOptionKeys, "','") + "')"
}

func readModelPricing(db *gorm.DB) (*storedModelPricing, error) {
	var rows []Option
	// In key order, the order in which every save locks option rows.
	if err := db.Where(modelPricingRowsCondition()).Order(commonKeyCol).Find(&rows).Error; err != nil {
		return nil, err
	}
	stored := &storedModelPricing{values: defaultPricingMaps(), invalid: make(map[string]map[string]any), damaged: make(map[string]error)}
	counts := make(map[string]int)
	for _, row := range rows {
		if !IsModelPricingOption(row.Key) {
			// MySQL also finds a row stored under another spelling.
			continue
		}
		counts[row.Key]++
		if strings.TrimSpace(row.Value) == "" {
			row.Value = "{}"
		}
		if err := stored.set(row.Key, row.Value); err != nil {
			stored.damaged[row.Key] = err
		}
	}
	for _, key := range modelPricingOptionKeys {
		switch counts[key] {
		case 0:
			stored.missing = append(stored.missing, key)
		case 1:
		default:
			stored.duplicated = append(stored.duplicated, key)
		}
	}
	return stored, nil
}

// set replaces the values of one row by the JSON object raw, or empties them
// and returns why raw is none.
func (stored *storedModelPricing) set(key, raw string) error {
	stored.values[key], stored.invalid[key] = make(map[string]any), nil
	var entries map[string]any
	if err := common.UnmarshalJsonStr(raw, &entries); err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	if entries == nil {
		return fmt.Errorf("%s must be a JSON object", key)
	}
	stored.values[key], stored.invalid[key] = splitModelPricingRow(key, entries)
	return nil
}

// splitModelPricingRow separates the values of a type the row cannot have.
func splitModelPricingRow(key string, entries map[string]any) (valid, invalid map[string]any) {
	valid, invalid = entries, make(map[string]any)
	for name, value := range entries {
		usable := false
		if strings.HasPrefix(key, "billing_setting.") {
			_, usable = value.(string)
		} else {
			_, usable = value.(float64)
		}
		if !usable {
			invalid[name] = value
			delete(valid, name)
		}
	}
	return valid, invalid
}

// encodeRows returns the rows as they are stored, by key, without the damaged
// ones.
func (stored *storedModelPricing) encodeRows() (map[string]string, error) {
	rows := make(map[string]string, len(stored.values))
	for key, entries := range stored.values {
		if stored.damaged[key] != nil {
			continue
		}
		if len(stored.invalid[key]) > 0 {
			entries = maps.Clone(entries)
			maps.Copy(entries, stored.invalid[key])
		}
		encoded, err := common.Marshal(entries)
		if err != nil {
			return nil, err
		}
		rows[key] = string(encoded)
	}
	return rows, nil
}

// replace writes one complete model draft.
func (stored *storedModelPricing) replace(name string, draft PricingValues) {
	replaceModelPricing(stored.invalid, name, nil)
	replaceModelPricing(stored.values, name, draft)
}

func (stored *storedModelPricing) problems() []ModelPricingProblem {
	var problems []ModelPricingProblem
	for _, key := range modelPricingOptionKeys {
		if err := stored.damaged[key]; err != nil {
			problems = append(problems, ModelPricingProblem{Key: key, Error: err.Error()})
		} else if len(stored.invalid[key]) > 0 {
			problems = append(problems, ModelPricingProblem{Key: key, Models: slices.Sorted(maps.Keys(stored.invalid[key]))})
		}
	}
	return problems
}

func modelPricingValues(values map[string]map[string]any, name string) PricingValues {
	result := make(PricingValues)
	for _, key := range modelPricingOptionKeys {
		if key == billing_setting.PluginBillingExprOption {
			variants := make(map[string]any)
			for variant, expression := range values[key] {
				if plugin, model, ok := billing_setting.SplitPluginBillingExprKey(variant); ok && model == name {
					variants[plugin] = expression
				}
			}
			if len(variants) > 0 {
				result[key] = variants
			}
			continue
		}
		if value, exists := values[key][name]; exists {
			result[key] = value
		}
	}
	return result
}

// replaceModelPricing writes one complete model draft into the option maps.
// Plugin expressions are grouped in the draft and flattened only in storage.
func replaceModelPricing(values map[string]map[string]any, name string, draft PricingValues) {
	for _, key := range modelPricingOptionKeys {
		if key == billing_setting.PluginBillingExprOption {
			for variant := range values[key] {
				if _, model, ok := billing_setting.SplitPluginBillingExprKey(variant); ok && model == name {
					delete(values[key], variant)
				}
			}
			variants, _ := draft[key].(map[string]any)
			for plugin, expr := range variants {
				values[key][billing_setting.PluginBillingExprKey(plugin, name)] = expr
			}
			continue
		}
		delete(values[key], name)
		if value, exists := draft[key]; exists {
			values[key][name] = value
		}
	}
}

func effectiveModelPricing(values map[string]map[string]any, name string) PricingValues {
	result := modelPricingValues(values, name)
	// Legacy wildcard aliases are resolved by the same normalization as relay.
	alias := ratio_setting.FormatMatchingModelName(name)
	for _, key := range []string{"ModelPrice", "ModelRatio", "CompletionRatio", "AudioRatio", "AudioCompletionRatio"} {
		delete(result, key)
		if value, exists := values[key][alias]; exists {
			result[key] = value
		}
	}
	mode, _ := result["billing_setting.billing_mode"].(string)
	if mode == "" {
		_, hasPrice := result["ModelPrice"]
		_, hasRatio := result["ModelRatio"]
		if _, builtin := billing_setting.GetBuiltinBillingExpr(name); builtin && !hasPrice && !hasRatio {
			mode = "tiered_expr"
		}
	}
	if mode == "tiered_expr" {
		result["billing_setting.billing_mode"] = mode
		if _, exists := result["billing_setting.billing_expr"]; !exists {
			if expression, ok := billing_setting.GetBuiltinBillingExpr(name); ok {
				result["billing_setting.billing_expr"] = expression
			}
		}
		return result
	}
	if _, exists := result["ModelPrice"]; exists {
		return result
	}
	if _, exists := result["ModelRatio"]; !exists && operation_setting.SelfUseModeEnabled {
		result["ModelRatio"] = float64(37.5)
	}
	// Completion ratios include engine-enforced model defaults. Expose their
	// effective value without persisting them into the editable configuration.
	var configuredCompletion *float64
	if ratio, exists := result["CompletionRatio"].(float64); exists {
		configuredCompletion = &ratio
	}
	result["CompletionRatio"] = ratio_setting.ResolveCompletionRatio(name, configuredCompletion).Ratio
	for key, fallback := range map[string]float64{
		"CacheRatio":       ratio_setting.DefaultCacheRatio,
		"CreateCacheRatio": ratio_setting.DefaultCreateCacheRatio,
		"ImageRatio":       ratio_setting.DefaultImageRatio,
	} {
		if _, exists := result[key]; !exists {
			result[key] = fallback
		}
	}
	return result
}

func pricingConfig(name, key string, effective PricingValues) billing_setting.PriceConfig {
	price := billing_setting.PriceConfig{Model: name, Tiered: effective["billing_setting.billing_mode"] == billing_setting.BillingModeTieredExpr}
	price.Expression, price.HasExpression = effective["billing_setting.billing_expr"].(string)
	overrides, _ := effective[billing_setting.PluginBillingExprOption].(map[string]any)
	price.Override, price.HasOverride = overrides[key].(string)
	_, price.PerCall = effective["ModelPrice"]
	_, price.Ratio = effective["ModelRatio"]
	return price
}

func modelPricingEntry(values map[string]map[string]any, g *jsplugin.RoutingGeneration, name string, scope *priceScope) ModelPricingEntry {
	configured := modelPricingValues(values, name)
	effective := effectiveModelPricing(values, name)
	entry := ModelPricingEntry{
		ModelName:               name,
		Version:                 ModelPricingVersion(configured),
		Configured:              configured,
		ModelPricingDescription: ModelPricingDescription{Effective: effective},
		OrdinaryChannelIDs:      []int{},
		OrdinaryPriced:          pricingConfig(name, "", effective).Ordinary(),
	}
	entry.CacheWriteMode = ResolveCacheWriteMode(name, configured)
	entry.BillingDetails = ResolveLegacyBillingDetails(name, effective, configured)
	if scope == nil {
		declared, plugins := pricingProviders(g, name)
		scope = &priceScope{declared: declared, plugins: plugins}
	}
	entry.OrdinaryChannelIDs = append(entry.OrdinaryChannelIDs, scope.ordinary.ids...)
	slices.Sort(entry.OrdinaryChannelIDs)
	if plugin, ok := g.GetByModel(scope.declared); ok {
		entry.UsageSchema, _ = plugin.Meta.UsageForModel(scope.declared)
	} else if target, ok := ResolveTaskModelAlias(g, name); ok {
		if plugin, found := g.Get(target.PluginKey); found {
			entry.UsageSchema, _ = plugin.Meta.UsageForModel(target.Declared)
		}
	}
	variants, _ := configured[billing_setting.PluginBillingExprOption].(map[string]any)
	keys := make(map[string]bool, len(variants)+len(scope.plugins))
	for key := range variants {
		keys[key] = false
	}
	for _, p := range scope.plugins {
		keys[p.Meta.Key] = true
	}
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		config := pricingConfig(name, key, effective)
		variant := ModelPricingPluginVariant{
			PluginKey: key, PluginName: key, Configured: config.Override,
			ChannelIDs: []int{}, UsageSchema: map[string]jsplugin.UsageFieldSchema{},
		}
		plugin, exists := g.Get(key)
		if exists {
			variant.PluginName, variant.Icon = plugin.Meta.Name, plugin.Meta.Icon
		}
		if !exists || !keys[key] {
			variant.Stale = true
			entry.PluginVariants = append(entry.PluginVariants, variant)
			continue
		}
		if binding := scope.providers[key]; binding != nil {
			variant.ChannelIDs = append(variant.ChannelIDs, binding.ids...)
			slices.Sort(variant.ChannelIDs)
		}
		schema, examples := plugin.Meta.UsageForModels(scope.declared, name)
		if schema != nil {
			variant.UsageSchema = schema
		}
		variant.UsageExamples = examples
		variant.Relay = plugin.Meta.RelaysModel(name)
		var mapped billing_setting.PriceConfig
		if scope.declared != name {
			mapped = pricingConfig(scope.declared, key, effectiveModelPricing(values, scope.declared))
		}
		price := config.TaskPrice(mapped, variant.Relay)
		variant.Effective, variant.PriceSource, variant.PriceModel = price.Expression, price.Source, price.Model
		variant.Issue = price.Issue(variant.Relay, schema)
		variant.Compatible = price.Tiered && variant.Issue == ""
		entry.PluginVariants = append(entry.PluginVariants, variant)
	}
	return entry
}

// PreviewModelPricing resolves a complete editable draft using the same defaults
// as the saved-price display and conversion. It has no write side effects.
func PreviewModelPricing(name string, draft PricingValues) (PricingValues, error) {
	entry, err := PreviewModelPricingEntry(name, draft)
	if err != nil {
		return nil, err
	}
	return entry.Effective, nil
}

func PreviewModelPricingEntry(name string, draft PricingValues) (*ModelPricingEntry, error) {
	if draft == nil {
		return nil, errors.New("pricing draft is required")
	}
	stored, err := readModelPricing(DB)
	if err != nil {
		return nil, err
	}
	previous := modelPricingValues(stored.values, name)
	if err := validateModelPricing(name, draft, previous); err != nil {
		return nil, err
	}
	g, scopes, err := currentPricingScopes(name)
	if err != nil {
		return nil, err
	}
	replaceModelPricing(stored.values, name, draft)
	entry := modelPricingEntry(stored.values, g, name, scopes[name])
	return &entry, nil
}

// preview returns the effective prices of a draft, for the conversion of
// prices, which has no use for the rest of an entry.
func (stored *storedModelPricing) preview(name string, draft PricingValues) (PricingValues, error) {
	previous := modelPricingValues(stored.values, name)
	if err := validateModelPricing(name, draft, previous); err != nil {
		return nil, err
	}
	// The rows are shared with other previews: put the model back afterwards.
	replaceModelPricing(stored.values, name, draft)
	defer replaceModelPricing(stored.values, name, previous)
	return effectiveModelPricing(stored.values, name), nil
}

// currentPricingScopes returns the scopes of the models that enabled channels
// serve, or of those named, and the plugins they belong to.
func currentPricingScopes(names ...string) (*jsplugin.RoutingGeneration, map[string]*priceScope, error) {
	abilities, err := enabledAbilitiesWithChannels(names...)
	if err != nil {
		return nil, nil, err
	}
	g := jsplugin.DefaultRegistry.Generation()
	return g, pricingScopes(g, abilities), nil
}

// modelPricingEntries describes the prices of the named models, sorted by name.
func modelPricingEntries(values map[string]map[string]any, names []string, g *jsplugin.RoutingGeneration, scopes map[string]*priceScope) []ModelPricingEntry {
	entries := make([]ModelPricingEntry, 0, len(names))
	for _, name := range slices.Sorted(slices.Values(names)) {
		entries = append(entries, modelPricingEntry(values, g, name, scopes[name]))
	}
	return entries
}

func GetModelPricingSnapshot(names []string) (*ModelPricingSnapshot, error) {
	g, scopes, err := currentPricingScopes(names...)
	if err != nil {
		return nil, err
	}
	stored, err := readModelPricing(DB)
	if err != nil {
		return nil, err
	}
	return stored.snapshot(names, g, scopes)
}

func (stored *storedModelPricing) snapshot(names []string, g *jsplugin.RoutingGeneration, scopes map[string]*priceScope) (*ModelPricingSnapshot, error) {
	values := stored.values
	builtins := billing_setting.GetBuiltinBillingExprCopy()
	if len(names) == 0 {
		nameSet := make(map[string]bool)
		for key, entries := range values {
			for name := range entries {
				if key == billing_setting.PluginBillingExprOption {
					_, model, ok := billing_setting.SplitPluginBillingExprKey(name)
					if !ok {
						continue
					}
					name = model
				}
				nameSet[name] = true
			}
		}
		// Include unpriced active task models so the editor can show their
		// channel bindings. Unused built-in prices stay out of the snapshot.
		for name, scope := range scopes {
			if _, builtin := builtins[name]; builtin || slices.ContainsFunc(scope.plugins, func(p *jsplugin.LoadedPlugin) bool { return len(scope.providers[p.Meta.Key].ids) > 0 }) {
				nameSet[name] = true
			}
		}
		maps.DeleteFunc(builtins, func(name, _ string) bool { return !nameSet[name] })
		for name := range nameSet {
			names = append(names, name)
		}
	}
	result := &ModelPricingSnapshot{Entries: modelPricingEntries(values, names, g, scopes), Options: make(map[string]string), EmptyVersion: ModelPricingVersion(PricingValues{}), Problems: stored.problems()}
	// Preserve the existing settings editor's full-map interface. Built-in
	// expressions are display defaults only; per-model writes do not persist them.
	options := maps.Clone(values)
	modes, expressions := maps.Clone(values["billing_setting.billing_mode"]), maps.Clone(values["billing_setting.billing_expr"])
	options["billing_setting.billing_mode"], options["billing_setting.billing_expr"] = modes, expressions
	for name, expression := range builtins {
		effective := effectiveModelPricing(values, name)
		if effective["billing_setting.billing_mode"] != "tiered_expr" {
			continue
		}
		if _, ok := modes[name]; !ok {
			modes[name] = "tiered_expr"
		}
		if _, ok := expressions[name]; !ok {
			expressions[name] = expression
		}
	}
	for key, entries := range options {
		encoded, err := common.Marshal(entries)
		if err != nil {
			return nil, err
		}
		result.Options[key] = string(encoded)
	}
	return result, nil
}

// Reasons a plugin provider cannot charge a task model with the saved prices.
const (
	ModelPricingIssueUnconfigured = billing_setting.TaskPriceMissing
	ModelPricingIssueIncompatible = billing_setting.TaskPriceIncompatible
	ModelPricingIssueStale        = "stale"
)

type ModelPricingIssue struct {
	ModelName  string `json:"model_name"`
	PluginKey  string `json:"plugin_key"`
	PluginName string `json:"plugin_name"`
	Reason     string `json:"reason"`
}

// GetModelPricingIssues reads the provider variants of the pricing snapshot for
// every model a live plugin declares and an enabled channel serves, and every
// model a saved provider price names. A channel serves a declared model under
// its own spelling, a case variant or a channel alias. A provider of a served
// model with neither an expression nor a per-call price is unconfigured, and
// one whose expression reads usage its schema lacks is incompatible. A saved
// provider price whose plugin is not installed or whose installed version no
// longer declares the model is stale, whether or not a channel serves it. A
// plugin switched off keeps its prices for when it is switched back on. An
// empty pluginKey covers every plugin.
func GetModelPricingIssues(pluginKey string) ([]ModelPricingIssue, error) {
	generation, scopes, err := currentPricingScopes()
	if err != nil {
		return nil, err
	}
	names := make(map[string]bool)
	for name, scope := range scopes {
		for key, binding := range scope.providers {
			if len(binding.ids) > 0 && (pluginKey == "" || pluginKey == key) {
				names[name] = true
			}
		}
	}
	// Models of the installed versions of plugins with saved prices that are
	// missing from the live generation, such as plugins switched off.
	stopped := make(map[string][]string)
	for key := range billing_setting.GetPluginBillingExprCopy() {
		plugin, name, ok := billing_setting.SplitPluginBillingExprKey(key)
		if !ok || (pluginKey != "" && plugin != pluginKey) {
			continue
		}
		names[name] = true
		if _, live := generation.Get(plugin); live {
			continue
		}
		if _, read := stopped[plugin]; read {
			continue
		}
		models, err := installedTaskPluginModels(plugin)
		if err != nil {
			return nil, err
		}
		stopped[plugin] = models
	}
	issues := make([]ModelPricingIssue, 0)
	if len(names) == 0 {
		return issues, nil
	}
	stored, err := readModelPricing(DB)
	if err != nil {
		return nil, err
	}
	for _, entry := range modelPricingEntries(stored.values, slices.Collect(maps.Keys(names)), generation, scopes) {
		for _, variant := range entry.PluginVariants {
			if pluginKey != "" && variant.PluginKey != pluginKey {
				continue
			}
			reason := variant.Issue
			if variant.Stale {
				if slices.Contains(stopped[variant.PluginKey], entry.ModelName) {
					continue
				}
				reason = ModelPricingIssueStale
			} else if len(variant.ChannelIDs) == 0 || reason == "" {
				continue
			}
			name := entry.ModelName
			if !variant.Stale && variant.Configured == "" {
				if scope := scopes[name]; scope != nil && (variant.PriceModel != name || variant.PriceSource == "") {
					name = scope.declared
				}
			}
			issues = append(issues, ModelPricingIssue{ModelName: name, PluginKey: variant.PluginKey, PluginName: variant.PluginName, Reason: reason})
		}
	}
	slices.SortFunc(issues, func(a, b ModelPricingIssue) int {
		if a.ModelName == b.ModelName {
			return strings.Compare(a.PluginKey, b.PluginKey)
		}
		return strings.Compare(a.ModelName, b.ModelName)
	})
	return slices.Compact(issues), nil
}

// installedTaskPluginModels returns the models declared by the installed version
// of a plugin: its active override row, or else its built-in. A plugin that is
// not installed declares none, and neither does a stored source that no longer
// compiles.
func installedTaskPluginModels(key string) ([]string, error) {
	row, err := GetTaskPluginVersion(key, "")
	if err == nil {
		loaded, compileErr := jsplugin.CompilePlugin(string(row.Source), jsplugin.Options{Key: row.Key, Version: row.Version})
		if compileErr != nil {
			return nil, nil
		}
		return loaded.Meta.Models, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	for _, meta := range jsplugin.DefaultRegistry.Snapshot().Factory {
		if meta.Key == key {
			return meta.Models, nil
		}
	}
	return nil, nil
}

func ValidateModelPricing(name string, values PricingValues) error {
	variants := make(map[string]any)
	for key, expression := range billing_setting.GetPluginBillingExprCopy() {
		if plugin, model, ok := billing_setting.SplitPluginBillingExprKey(key); ok && model == name {
			variants[plugin] = expression
		}
	}
	previous := PricingValues{billing_setting.PluginBillingExprOption: variants}
	if expression, ok := billing_setting.GetBillingExpr(name); ok {
		previous["billing_setting.billing_expr"] = expression
	}
	return validateModelPricing(name, values, previous)
}

// Writes pass the locked database snapshot here, so allowing an unchanged stale
// override cannot bypass validation through an out-of-date process-local cache.
func validateModelPricing(name string, values, previous PricingValues) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("model name is required")
	}
	generation := jsplugin.DefaultRegistry.Generation()
	previousVariants, _ := previous[billing_setting.PluginBillingExprOption].(map[string]any)
	variants := map[string]any{}
	if value, exists := values[billing_setting.PluginBillingExprOption]; exists {
		var ok bool
		variants, ok = value.(map[string]any)
		if !ok || variants == nil {
			return errors.New("plugin billing expressions must be a plugin-to-expression object")
		}
		for key, value := range variants {
			expression, ok := value.(string)
			if !ok || strings.TrimSpace(expression) == "" {
				return fmt.Errorf("model %s: plugin %s: billing expression is required", name, key)
			}
			plugin, exists := generation.Get(key)
			declared := false
			usageModel := name
			if exists {
				_, usageModel, declared = ResolveTaskPluginModel(generation, name, plugin.Meta.Models)
				if declared {
					declared, _ = jsplugin.TaskModelBinding(plugin.Meta, usageModel)
				}
			}
			// An unchanged override stays saveable after its plugin disappears or
			// stops declaring the model. A sole provider also keeps it after
			// narrowing its usage profile; relay checks shared models against
			// each profile, so their prices must follow it.
			if previousVariants[key] == expression && (!declared || !generation.SharedModel(usageModel)) {
				continue
			}
			if !declared {
				return fmt.Errorf("model %s: plugin %s does not declare this model", name, key)
			}
			schema, _ := plugin.Meta.UsageForModel(usageModel)
			if err := billing_setting.SmokeTestTaskExpr(expression, schema); err != nil {
				return fmt.Errorf("model %s: plugin %s: %w", name, key, err)
			}
		}
	}
	for key, value := range values {
		if key == billing_setting.PluginBillingExprOption {
			continue
		}
		if !IsModelPricingOption(key) {
			return fmt.Errorf("unsupported pricing field: %s", key)
		}
		if key == "billing_setting.billing_mode" {
			if value != "ratio" && value != "tiered_expr" {
				return errors.New("invalid billing mode")
			}
			continue
		}
		if key == "billing_setting.billing_expr" {
			expression, ok := value.(string)
			if !ok || strings.TrimSpace(expression) == "" {
				return errors.New("billing expression is required")
			}
			// Even a model expression currently shadowed by every provider must
			// compile; only its schema-specific smoke tests can be skipped.
			if _, err := billingexpr.CompileFromCache(expression); err != nil {
				return fmt.Errorf("model %s: %w", name, err)
			}
			// An unchanged expression a sole provider has been charging with keeps
			// its price after the plugin narrows its usage profile; relay checks
			// shared models against each profile, so their prices must follow it.
			unchanged := previous[key] == expression
			if !unchanged && billingexpr.UsedVars(expression)["u"] && billingexpr.UsesChatQuantities(expression) {
				return fmt.Errorf("model %s: an expression cannot read both u() usage facts and chat request quantities such as token counts or image_count", name)
			}
			var err error
			if plugins := generation.PluginsByModel(name); len(plugins) > 0 {
				// A chat price is tested as one; the plugins it cannot price
				// show as unconfigured and reject tasks until they get a price.
				chatPrice := false
				for _, plugin := range plugins {
					_, overridden := variants[plugin.Meta.Key]
					_, wasOverridden := previousVariants[plugin.Meta.Key]
					if overridden || (unchanged && !wasOverridden && len(plugins) == 1) {
						continue
					}
					if !billing_setting.TaskPriceExpr(expression, false, plugin.Meta.RelaysModel(name)) {
						chatPrice = true
						continue
					}
					schema, _ := plugin.Meta.UsageForModel(name)
					if err = billing_setting.SmokeTestTaskExpr(expression, schema); err != nil {
						return fmt.Errorf("model %s: plugin %s: %w", name, plugin.Meta.Key, err)
					}
				}
				if chatPrice && !unchanged {
					err = billing_setting.SmokeTestExpr(expression)
				}
			} else if target, resolved := ResolveTaskModelAlias(generation, name); resolved {
				plugin, ok := generation.Get(target.PluginKey)
				switch {
				case !ok:
					err = billing_setting.SmokeTestExpr(expression)
				case !billing_setting.TaskPriceExpr(expression, false, plugin.Meta.RelaysModel(name)):
					if !unchanged {
						err = billing_setting.SmokeTestExpr(expression)
					}
				case !unchanged || generation.SharedModel(target.Declared):
					schema, _ := plugin.Meta.UsageForModel(target.Declared)
					err = billing_setting.SmokeTestTaskExpr(expression, schema)
				}
			} else if !unchanged || len(billingexpr.UsedUsageKeys(expression)) == 0 {
				err = billing_setting.SmokeTestExpr(expression)
			}
			// With no remaining plugin, an unchanged stored usage expression has
			// no schema to test. Preserve it so removing stale overrides or saving
			// other model prices does not become impossible.
			if err != nil {
				return fmt.Errorf("model %s: %w", name, err)
			}
			continue
		}
		number, ok := value.(float64)
		if !ok || math.IsNaN(number) || math.IsInf(number, 0) || number < 0 {
			return fmt.Errorf("%s must be a finite, non-negative number", key)
		}
	}
	if values["billing_setting.billing_mode"] == "tiered_expr" {
		if _, exists := values["billing_setting.billing_expr"]; !exists {
			if _, builtin := billing_setting.GetBuiltinBillingExpr(name); !builtin {
				return errors.New("billing expression is required")
			}
		}
	}
	return nil
}

// UpdateModelPricing is SaveModelPricing for callers that do not need the
// saved prices.
func UpdateModelPricing(changes []ModelPricingChange) error {
	_, err := SaveModelPricing(changes)
	return err
}

// SaveModelPricing stores the changes together, all or none, and returns the
// saved prices of their models. When it refuses models, a
// *ModelPricingRefusedError names each of them. A model that has the wanted
// prices already is no conflict, whatever its version: the same request was
// saved before and only its answer got lost.
func SaveModelPricing(changes []ModelPricingChange) ([]ModelPricingEntry, error) {
	ctx, cancel := context.WithTimeout(context.Background(), modelPricingSaveLimit)
	defer cancel()
	return saveModelPricing(ctx, changes)
}

func saveModelPricing(ctx context.Context, changes []ModelPricingChange) ([]ModelPricingEntry, error) {
	if len(changes) == 0 {
		return nil, errors.New("select model pricing changes before saving")
	}
	defaults := defaultPricingMaps()
	names := make([]string, len(changes))
	for i, change := range changes {
		names[i] = change.ModelName
	}
	// The scopes are for the answer, which must not fail once the prices are
	// stored: they are read before that. A fresh price list has them already.
	g, scopes := builtPricingScopes()
	if g == nil {
		var err error
		if g, scopes, err = currentPricingScopes(names...); err != nil {
			return nil, nothingSaved(err)
		}
	}
	saved, err := mutateModelPricingOptions(ctx, func(_ *gorm.DB, stored *storedModelPricing) error {
		refused := &ModelPricingRefusedError{}
		seen := make(map[string]bool, len(changes))
		for _, change := range changes {
			name := change.ModelName
			if seen[name] {
				refused.refuse(name, ModelPricingRefusedInvalid, fmt.Errorf("duplicate model pricing change: %s", name))
				continue
			}
			seen[name] = true
			if stored.has(change, defaults) {
				continue
			}
			previous := modelPricingValues(stored.values, name)
			if change.ExpectedVersion != ModelPricingVersion(previous) {
				refused.refuse(name, ModelPricingRefusedConflict, fmt.Errorf("%w: %s", ErrModelPricingConflict, name))
				continue
			}
			pricing := change.wanted(defaults)
			if key := stored.damagedKey(pricing); key != "" {
				refused.refuse(name, ModelPricingRefusedDamaged, damagedModelPricingError(name, key))
				continue
			}
			if err := validateModelPricing(name, pricing, previous); err != nil {
				refused.refuse(name, ModelPricingRefusedInvalid, err)
				continue
			}
			stored.replace(name, pricing)
		}
		if len(refused.Models) > 0 {
			return refused
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return modelPricingEntries(saved.values, names, g, scopes), nil
}

// ModelPricingCheck tells which changes of a save are stored.
type ModelPricingCheck struct {
	Entries   []ModelPricingEntry `json:"entries"`
	NotStored []string            `json:"not_stored"`
}

// CheckModelPricing reads whether the models have the prices the changes give
// them, for a save whose answer did not arrive. It writes nothing.
func CheckModelPricing(changes []ModelPricingChange) (*ModelPricingCheck, error) {
	names := make([]string, len(changes))
	for i, change := range changes {
		names[i] = change.ModelName
	}
	g, scopes, err := currentPricingScopes(names...)
	if err != nil {
		return nil, err
	}
	stored, err := readModelPricing(DB)
	if err != nil {
		return nil, err
	}
	defaults := defaultPricingMaps()
	check := &ModelPricingCheck{NotStored: []string{}}
	for _, change := range changes {
		if !stored.has(change, defaults) {
			check.NotStored = append(check.NotStored, change.ModelName)
		}
	}
	check.Entries = modelPricingEntries(stored.values, names, g, scopes)
	return check, nil
}

// wanted is the complete price the change gives its model.
func (change ModelPricingChange) wanted(defaults map[string]map[string]any) PricingValues {
	if change.Reset {
		return modelPricingValues(defaults, change.ModelName)
	}
	return change.Pricing
}

// has reports that the model of the change has exactly the prices it wants.
func (stored *storedModelPricing) has(change ModelPricingChange, defaults map[string]map[string]any) bool {
	if len(modelPricingValues(stored.invalid, change.ModelName)) > 0 {
		return false
	}
	wanted := maps.Clone(change.wanted(defaults))
	// Without plugin prices the stored configuration has no plugin object.
	if variants, ok := wanted[billing_setting.PluginBillingExprOption].(map[string]any); ok && len(variants) == 0 {
		delete(wanted, billing_setting.PluginBillingExprOption)
	}
	if wanted == nil {
		wanted = PricingValues{}
	}
	return ModelPricingVersion(wanted) == ModelPricingVersion(modelPricingValues(stored.values, change.ModelName))
}

// damagedKey returns a row that pricing needs and that is not a JSON object.
func (stored *storedModelPricing) damagedKey(pricing PricingValues) string {
	for _, key := range modelPricingOptionKeys {
		if _, needed := pricing[key]; needed && stored.damaged[key] != nil {
			return key
		}
	}
	return ""
}

func damagedModelPricingError(name, key string) error {
	return common.NewMessage("The price of {{model}} belongs in the setting {{key}}, whose stored value is damaged. Repair that setting first.", map[string]any{"model": name, "key": key})
}

// UpdateModelPricingOptions keeps legacy single-option callers on the same
// locking, validation and transaction path as the model-level API. It replaces
// whole rows, also damaged ones, and validates the models it changes: a stored
// price that is no longer valid stays as it is and is no reason to refuse the
// others.
func UpdateModelPricingOptions(updates map[string]string) error {
	ctx, cancel := context.WithTimeout(context.Background(), modelPricingSaveLimit)
	defer cancel()
	_, err := mutateModelPricingOptions(ctx, func(_ *gorm.DB, stored *storedModelPricing) error {
		previous, previousInvalid := maps.Clone(stored.values), maps.Clone(stored.invalid)
		names := make(map[string]bool)
		for key, raw := range updates {
			if !IsModelPricingOption(key) {
				return fmt.Errorf("unsupported pricing field: %s", key)
			}
			if err := stored.set(key, raw); err != nil {
				return err
			}
			delete(stored.damaged, key)
			for _, entries := range []map[string]any{previous[key], previousInvalid[key], stored.values[key], stored.invalid[key]} {
				for name := range entries {
					if key == billing_setting.PluginBillingExprOption {
						_, model, ok := billing_setting.SplitPluginBillingExprKey(name)
						if !ok {
							return fmt.Errorf("invalid plugin billing expression key: %s", name)
						}
						name = model
					}
					names[name] = true
				}
			}
		}
		refused := &ModelPricingRefusedError{}
		for _, name := range slices.Sorted(maps.Keys(names)) {
			before, after := modelPricingValues(previous, name), modelPricingValues(stored.values, name)
			invalid := modelPricingValues(stored.invalid, name)
			invalidChanged := ModelPricingVersion(invalid) != ModelPricingVersion(modelPricingValues(previousInvalid, name))
			if !invalidChanged && ModelPricingVersion(after) == ModelPricingVersion(before) {
				continue
			}
			if invalidChanged {
				// Let the validation name what is wrong with the new value.
				maps.Copy(after, invalid)
			}
			if err := validateModelPricing(name, after, before); err != nil {
				refused.refuse(name, ModelPricingRefusedInvalid, err)
			}
		}
		if len(refused.Models) > 0 {
			return refused
		}
		return nil
	})
	return err
}

// mutateModelPricingOptions stores what mutate changes in the pricing rows,
// puts it in force on this node and returns it. mutate runs again when the
// transaction does (see runSave), so what it fills in must stay that of the last
// run that got through. Prices alone have modelPricingSaveLimit as the deadline
// of ctx; a mutate that also changes the channels takes the longer the more
// there are, and has none.
func mutateModelPricingOptions(ctx context.Context, mutate func(tx *gorm.DB, stored *storedModelPricing) error) (*storedModelPricing, error) {
	task, err := newSyncTask(SyncTopicOptions)
	if err != nil {
		return nil, err
	}
	// The validation reads the channels when this view is too old. Do that
	// before any row is locked.
	loadFreshTaskAliasView(jsplugin.DefaultRegistry.Generation())
	// Saves of this node wait here until the one before is in force, so they
	// come into force in the order of their transactions. SQLite has no row
	// locks and needs it for the transactions too.
	modelPricingMutationMu.Lock()
	defer modelPricingMutationMu.Unlock()
	var saved *storedModelPricing
	var rows map[string]string
	var taskID int64
	if err := runSave(ctx, func(tx *gorm.DB) error {
		stored, err := lockModelPricing(tx)
		if err != nil {
			return err
		}
		before, err := stored.encodeRows()
		if err != nil {
			return err
		}
		if err := mutate(tx, stored); err != nil {
			return err
		}
		after, err := stored.encodeRows()
		if err != nil {
			return err
		}
		saved, rows = stored, after
		var changed []Option
		for _, key := range modelPricingOptionKeys {
			if value, readable := after[key]; readable && value != before[key] {
				changed = append(changed, Option{Key: key, Value: value})
			}
		}
		if len(changed) == 0 && !stored.notify {
			return nil
		}
		if err := writeOptionRows(tx, changed, len(stored.duplicated) > 0); err != nil {
			return err
		}
		return addOptionSyncTask(tx, task, &taskID)
	}, optionSaveStored(task)); err != nil {
		if errors.Is(err, context.DeadlineExceeded) && !errors.As(err, new(*common.Message)) {
			// ctx ended before the COMMIT: the save waited too long for the ones
			// before it or for the database.
			err = nothingSaved(err)
		}
		return nil, err
	}
	expectNewestSyncTask(SyncTopicOptions, taskID)
	publishOptions(rows)
	return saved, nil
}

// lockModelPricing reads the pricing rows and locks them until tx ends. It
// creates missing ones first, so that the first saves of a new database also
// wait for each other.
func lockModelPricing(tx *gorm.DB) (*storedModelPricing, error) {
	stored, err := readModelPricing(lockForUpdate(tx))
	if err != nil {
		return nil, err
	}
	if len(stored.missing) > 0 {
		defaults := defaultPricingMaps()
		rows := make([]Option, len(stored.missing))
		for i, key := range stored.missing {
			encoded, err := common.Marshal(defaults[key])
			if err != nil {
				return nil, err
			}
			rows[i] = Option{Key: key, Value: string(encoded)}
		}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&rows).Error; err != nil {
			return nil, err
		}
		// Another save may have created them since they were read.
		if stored, err = readModelPricing(lockForUpdate(tx)); err != nil {
			return nil, err
		}
		if len(stored.missing) > 0 {
			return nil, fmt.Errorf("the options table has no row %s, but one the database treats as the same key", strings.Join(stored.missing, ", "))
		}
	}
	if len(stored.duplicated) > 0 {
		common.SysError(common.LogText("options table has duplicate pricing keys [%s]; the table is missing a primary key", strings.Join(stored.duplicated, ", ")))
	}
	return stored, nil
}

// modelPricingLoaded names the pricing rows this node has read since it
// started; the caller of applyModelPricingOption guards it.
var modelPricingLoaded = make(map[string]bool)

// applyModelPricingOption puts one stored pricing row in force on this node.
// Values that no price can have are left out, so their models have no price
// instead of a price of 0, and the error names them. A row that is not a JSON
// object changes nothing: the prices known before stay in force. A node that
// has never known them takes none, not the built-in ones. The caller calls
// invalidatePricingPrices afterwards.
func applyModelPricingOption(key, value string) error {
	row := &storedModelPricing{values: make(map[string]map[string]any), invalid: make(map[string]map[string]any)}
	if strings.TrimSpace(value) == "" {
		value = "{}"
	}
	problem := row.set(key, value)
	if problem != nil {
		if modelPricingLoaded[key] {
			return problem
		}
		value = "{}"
	}
	modelPricingLoaded[key] = true
	if len(row.invalid[key]) > 0 {
		problem = fmt.Errorf("%s has unusable prices for %s", key, strings.Join(slices.Sorted(maps.Keys(row.invalid[key])), ", "))
		usable, err := common.Marshal(row.values[key])
		if err != nil {
			return err
		}
		value = string(usable)
	}
	defer ratio_setting.InvalidateExposedDataCache()
	var err error
	switch key {
	case "ModelRatio":
		err = ratio_setting.UpdateModelRatioByJSONString(value)
	case "CompletionRatio":
		err = ratio_setting.UpdateCompletionRatioByJSONString(value)
	case "ModelPrice":
		err = ratio_setting.UpdateModelPriceByJSONString(value)
	case "CacheRatio":
		err = ratio_setting.UpdateCacheRatioByJSONString(value)
	case "CreateCacheRatio":
		err = ratio_setting.UpdateCreateCacheRatioByJSONString(value)
	case "ImageRatio":
		err = ratio_setting.UpdateImageRatioByJSONString(value)
	case "AudioRatio":
		err = ratio_setting.UpdateAudioRatioByJSONString(value)
	case "AudioCompletionRatio":
		err = ratio_setting.UpdateAudioCompletionRatioByJSONString(value)
	default:
		section, field, _ := strings.Cut(key, ".")
		err = config.UpdateConfigFromMap(config.GlobalConfig.Get(section), map[string]string{field: value})
	}
	return errors.Join(problem, err)
}
