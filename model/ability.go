package model

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/setting/ratio_setting"

	"github.com/samber/lo"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type Ability struct {
	Group     string  `json:"group" gorm:"type:varchar(64);primaryKey;autoIncrement:false"`
	Model     string  `json:"model" gorm:"type:varchar(255);primaryKey;autoIncrement:false"`
	ChannelId int     `json:"channel_id" gorm:"primaryKey;autoIncrement:false;index"`
	Enabled   bool    `json:"enabled"`
	Priority  *int64  `json:"priority" gorm:"bigint;default:0;index"`
	Weight    uint    `json:"weight" gorm:"default:0;index"`
	Tag       *string `json:"tag" gorm:"index"`
}

type AbilityWithChannel struct {
	Ability
	ChannelType    int     `json:"channel_type"`
	TaskSetting    *string `json:"-"`
	PluginSettings *string `json:"-"`
}

func GetAllEnableAbilityWithChannels() ([]AbilityWithChannel, error) {
	return enabledPricingAbilities(nil, nil)
}

func enabledPricingAbilities(models, groups []string) ([]AbilityWithChannel, error) {
	var abilities []AbilityWithChannel
	query := DB.Table("abilities")
	if len(models) > 0 && len(models) <= 1000 {
		query = query.Where("abilities.model IN ?", models)
	}
	if len(groups) > 0 {
		query = query.Where("abilities."+commonGroupCol+" IN ?", groups)
	}
	err := query.
		// Read bindings in the same snapshot as enabled groups. A later
		// channel-cache lookup can miss a just-enabled provider.
		Select("abilities.*, channels.type as channel_type, CASE WHEN channels.type IN (?, ?) THEN channels.setting END as task_setting, "+
			"CASE WHEN channels.type = ? THEN channels.settings END as plugin_settings",
			constant.ChannelTypeTaskPlugin, constant.ChannelTypeNewAPI, constant.ChannelTypeTaskPlugin).
		Joins("left join channels on abilities.channel_id = channels.id").
		Where("abilities.enabled = ?", true).
		Scan(&abilities).Error
	return abilities, err
}

// enabledAbilitiesWithChannels is GetAllEnableAbilityWithChannels, or its part
// for the named models, made from the memory channel cache while it is on and
// loaded, in the same order.
func enabledAbilitiesWithChannels(models ...string) ([]AbilityWithChannel, error) {
	if abilities, ok := cachedEnabledAbilities(models); ok {
		return abilities, nil
	}
	return enabledPricingAbilities(models, nil)
}

func cachedEnabledAbilities(models []string) ([]AbilityWithChannel, bool) {
	if !common.MemoryCacheEnabled {
		return nil, false
	}
	channelSyncLock.RLock()
	defer channelSyncLock.RUnlock()
	snapshot := enabledModelsSnapshot.Load()
	if channelsIDM == nil || snapshot == nil {
		return nil, false
	}
	named := make(map[string]bool, len(models))
	for _, model := range models {
		named[model] = true
	}
	var abilities []AbilityWithChannel
	for _, group := range slices.SortedFunc(maps.Keys(snapshot.byGroup), compareModelNames) {
		for _, model := range snapshot.byGroup[group] {
			if len(named) > 0 && !named[model] {
				continue
			}
			for _, id := range slices.Sorted(slices.Values(group2model2channels[group][model])) {
				channel := channelsIDM[id]
				ability := AbilityWithChannel{
					Ability: Ability{Group: group, Model: model, ChannelId: id, Enabled: true,
						Priority: channel.Priority, Weight: uint(channel.GetWeight()), Tag: channel.Tag},
					ChannelType: channel.Type,
				}
				if channel.Type == constant.ChannelTypeTaskPlugin || channel.Type == constant.ChannelTypeNewAPI {
					ability.TaskSetting = channel.Setting
				}
				if channel.Type == constant.ChannelTypeTaskPlugin {
					ability.PluginSettings = &channel.OtherSettings
				}
				abilities = append(abilities, ability)
			}
		}
	}
	return abilities, true
}

func GetGroupEnabledModels(group string) []string {
	var models []string
	// Find distinct models
	DB.Table("abilities").Where(commonGroupCol+" = ? and enabled = ?", group, true).Distinct("model").Pluck("model", &models)
	return models
}

// PluginReadChannels retains the channel and group behind each visible
// model. A model name alone cannot establish which plugin or project owns it.
func PluginReadChannels(ctx context.Context, groups []string, pinnedID int) ([]Channel, map[int][]Ability, error) {
	if len(groups) == 0 {
		return nil, nil, nil
	}
	db := DB.WithContext(ctx)
	channels := db.Model(&Channel{}).Where("type = ? AND status = ?", constant.ChannelTypeTaskPlugin, common.ChannelStatusEnabled)
	if pinnedID != 0 {
		channels = channels.Where("id = ?", pinnedID)
	}
	var abilities []Ability
	err := db.Select("group", "model", "channel_id").
		Where(map[string]any{"group": groups, "enabled": true}).
		Where("channel_id IN (?)", channels.Select("id")).Find(&abilities).Error
	if err != nil {
		return nil, nil, err
	}
	byChannel := make(map[int][]Ability)
	var ids []int
	for _, ability := range abilities {
		// Some database collations compare group names case-insensitively.
		if !slices.Contains(groups, ability.Group) {
			continue
		}
		if _, seen := byChannel[ability.ChannelId]; !seen {
			ids = append(ids, ability.ChannelId)
		}
		byChannel[ability.ChannelId] = append(byChannel[ability.ChannelId], ability)
	}
	if len(ids) == 0 {
		return nil, nil, nil
	}
	// Load credentials only for a selected upstream, never for discovery.
	var result []Channel
	err = channels.Select("id", "type", "base_url", "setting", "settings", "group", "models", "priority", "weight").
		Where("id IN ?", ids).Find(&result).Error
	return result, byChannel, err
}

// IsModelConfiguredForGroups checks enabled and disabled channel abilities for
// the requested model and its routing name.
func IsModelConfiguredForGroups(groups []string, modelName string) (bool, error) {
	names := []string{modelName}
	if normalized := ratio_setting.RoutingMatchModelName(modelName); normalized != "" && normalized != modelName {
		names = append(names, normalized)
	}
	var ability Ability
	result := DB.Select("channel_id").Where(map[string]any{"group": groups, "model": names}).Limit(1).Find(&ability)
	return result.RowsAffected > 0, result.Error
}

func GetEnabledModels() []string {
	var models []string
	// Find distinct models
	DB.Table("abilities").Where("enabled = ?", true).Distinct("model").Pluck("model", &models)
	return models
}

func GetAllEnableAbilities() []Ability {
	var abilities []Ability
	DB.Find(&abilities, "enabled = ?", true)
	return abilities
}

func getPriority(group string, model string, retry int) (int, error) {

	var priorities []int
	err := DB.Model(&Ability{}).
		Select("DISTINCT(priority)").
		Where(commonGroupCol+" = ? and model = ? and enabled = ?", group, model, true).
		Order("priority DESC").              // 按优先级降序排序
		Pluck("priority", &priorities).Error // Pluck用于将查询的结果直接扫描到一个切片中

	if err != nil {
		// 处理错误
		return 0, err
	}

	if len(priorities) == 0 {
		// 如果没有查询到优先级，则返回错误
		return 0, errors.New("database consistency is broken")
	}

	// 确定要使用的优先级
	var priorityToUse int
	if retry >= len(priorities) {
		// 如果重试次数大于优先级数，则使用最小的优先级
		priorityToUse = priorities[len(priorities)-1]
	} else {
		priorityToUse = priorities[retry]
	}
	return priorityToUse, nil
}

func getChannelQuery(group string, model string, retry int) (*gorm.DB, error) {
	maxPrioritySubQuery := DB.Model(&Ability{}).Select("MAX(priority)").Where(commonGroupCol+" = ? and model = ? and enabled = ?", group, model, true)
	channelQuery := DB.Where(commonGroupCol+" = ? and model = ? and enabled = ? and priority = (?)", group, model, true, maxPrioritySubQuery)
	if retry != 0 {
		priority, err := getPriority(group, model, retry)
		if err != nil {
			return nil, err
		} else {
			channelQuery = DB.Where(commonGroupCol+" = ? and model = ? and enabled = ? and priority = ?", group, model, true, priority)
		}
	}

	return channelQuery, nil
}

// GetChannel is GetRandomSatisfiedChannel read from the database.
func GetChannel(
	group string,
	model string,
	retry int,
	filters []dto.ChannelFilter,
	tried ...int,
) (*Channel, error) {
	var abilities []Ability
	err := DB.Where(commonGroupCol+" = ? and model = ? and enabled = ?", group, model, true).Order("priority DESC, weight DESC").Find(&abilities).Error
	if err != nil {
		return nil, err
	}
	abilities, quotaExhausted := dropQuotaExhaustedAbilities(filterAbilitiesByConstraints(abilities, model, filters))
	// Like the memory cache, retry with the routing name (for example without
	// @ modifiers) when no channel serves the exact name, or all that do have
	// reached their quota limit.
	if normalized := ratio_setting.RoutingMatchModelName(model); len(abilities) == 0 && normalized != "" && normalized != model {
		err = DB.Where(commonGroupCol+" = ? and model = ? and enabled = ?", group, normalized, true).Order("priority DESC, weight DESC").Find(&abilities).Error
		if err != nil {
			return nil, err
		}
		var normalizedExhausted *ChannelQuotaExhaustedError
		abilities, normalizedExhausted = dropQuotaExhaustedAbilities(filterAbilitiesByConstraints(abilities, model, filters))
		if quotaExhausted == nil {
			quotaExhausted = normalizedExhausted
		}
	}
	if len(abilities) == 0 && quotaExhausted != nil {
		return nil, quotaExhausted
	}
	abilities, freeKeyExhausted := dropGeminiFreeKeyExhaustedAbilities(abilities, model, tried)
	if len(abilities) > 0 {
		priorities := make([]int64, 0)
		seen := make(map[int64]bool)
		for _, ability := range abilities {
			priority := int64(0)
			if ability.Priority != nil {
				priority = *ability.Priority
			}
			if !seen[priority] {
				seen[priority] = true
				priorities = append(priorities, priority)
			}
		}
		sort.Slice(priorities, func(i, j int) bool { return priorities[i] > priorities[j] })
		if retry >= len(priorities) {
			retry = len(priorities) - 1
		}
		targetPriority := priorities[retry]
		abilities = lo.Filter(abilities, func(ability Ability, _ int) bool {
			return ability.Priority == nil && targetPriority == 0 || ability.Priority != nil && *ability.Priority == targetPriority
		})
		// A free key channel the request tried and exhausted keeps its tier
		// but is chosen only when nothing else in the tier is left.
		if withRoom := lo.Filter(abilities, func(ability Ability, _ int) bool { return !freeKeyExhausted[ability.ChannelId] }); len(withRoom) > 0 {
			abilities = withRoom
		}
	}
	channel := Channel{}
	if len(abilities) > 0 {
		// Randomly choose one
		weightSum := uint(0)
		for _, ability_ := range abilities {
			weightSum += ability_.Weight + 10
		}
		// Randomly choose one
		weight := common.GetRandomInt(int(weightSum))
		for _, ability_ := range abilities {
			weight -= int(ability_.Weight) + 10
			//log.Printf("weight: %d, ability weight: %d", weight, *ability_.Weight)
			if weight <= 0 {
				channel.Id = ability_.ChannelId
				break
			}
		}
	} else {
		return nil, nil
	}
	err = DB.First(&channel, "id = ?", channel.Id).Error
	return &channel, err
}

// filterAbilitiesByConstraints applies the same ChannelSatisfiesFilters
// predicate used by the memory-cache path. A failed channel lookup fails
// closed when a task-plugin identity is required and fails open otherwise.
func filterAbilitiesByConstraints(abilities []Ability, modelName string, filters []dto.ChannelFilter) []Ability {
	if len(abilities) == 0 {
		return nil
	}

	channelIds := make([]int, 0, len(abilities))
	seen := make(map[int]struct{}, len(abilities))
	for _, ability := range abilities {
		if _, ok := seen[ability.ChannelId]; ok {
			continue
		}
		seen[ability.ChannelId] = struct{}{}
		channelIds = append(channelIds, ability.ChannelId)
	}

	var channels []*Channel
	if err := DB.Where("id IN ?", channelIds).Find(&channels).Error; err != nil {
		if identityFilterRequiresKey(filters) {
			return nil
		}
		return abilities
	}

	channelsByID := make(map[int]*Channel, len(channels))
	for _, channel := range channels {
		channelsByID[channel.Id] = channel
	}

	filtered := make([]Ability, 0, len(abilities))
	for _, ability := range abilities {
		channel := channelsByID[ability.ChannelId]
		if ok, _ := ChannelSatisfiesFilters(channel, modelName, filters); ok {
			filtered = append(filtered, ability)
		}
	}
	return filtered
}

func identityFilterRequiresKey(filters []dto.ChannelFilter) bool {
	for _, filter := range filters {
		if filter.Kind == dto.FilterTaskPluginIdentity && filter.TaskPluginKey != "" {
			return true
		}
	}
	return false
}

// abilityPair is a group and a model that the group can use on a channel.
type abilityPair struct{ group, model string }

// abilityPairs are the pairs of the channel's group list and model list, each
// once, as the lists write them. The abilities table, the memory cache and the
// price list all take a channel's pairs from here.
func (channel *Channel) abilityPairs() []abilityPair {
	models := channel.GetModels()
	groups := strings.Split(channel.Group, ",")
	pairs := make([]abilityPair, 0, len(models)*len(groups))
	seen := make(map[abilityPair]struct{}, len(models)*len(groups))
	for _, model := range models {
		for _, group := range groups {
			pair := abilityPair{group: group, model: model}
			if _, ok := seen[pair]; ok {
				continue
			}
			seen[pair] = struct{}{}
			pairs = append(pairs, pair)
		}
	}
	return pairs
}

// abilityFor is the ability the channel should have for pair.
func (channel *Channel) abilityFor(pair abilityPair) Ability {
	priority := channel.GetPriority()
	return Ability{
		Group:     pair.group,
		Model:     pair.model,
		ChannelId: channel.Id,
		Enabled:   channel.Status == common.ChannelStatusEnabled,
		Priority:  &priority,
		Weight:    uint(channel.GetWeight()),
		Tag:       channel.Tag,
	}
}

// abilityColumns are the columns every ability of a channel shares.
type abilityColumns struct {
	enabled  bool
	priority int64
	weight   uint
	hasTag   bool
	tag      string
}

func (ability *Ability) columns() (columns abilityColumns, complete bool) {
	columns = abilityColumns{enabled: ability.Enabled, weight: ability.Weight}
	if ability.Priority != nil {
		columns.priority = *ability.Priority
	}
	if ability.Tag != nil {
		columns.hasTag, columns.tag = true, *ability.Tag
	}
	return columns, ability.Priority != nil
}

func (columns abilityColumns) updates() map[string]any {
	updates := map[string]any{"enabled": columns.enabled, "priority": columns.priority, "weight": columns.weight, "tag": nil}
	if columns.hasTag {
		updates["tag"] = columns.tag
	}
	return updates
}

// abilitiesPerInsert keeps one INSERT below the placeholder limits of SQLite
// (32,766) and of MySQL and PostgreSQL (65,535), at seven a row.
const abilitiesPerInsert = 1000

func insertAbilities(tx *gorm.DB, abilities []Ability) error {
	for chunk := range slices.Chunk(abilities, abilitiesPerInsert) {
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&chunk).Error; err != nil {
			return err
		}
	}
	return nil
}

func addAbilitiesOf(tx *gorm.DB, channels []Channel) error {
	var abilities []Ability
	for i := range channels {
		for _, pair := range channels[i].abilityPairs() {
			abilities = append(abilities, channels[i].abilityFor(pair))
		}
	}
	return insertAbilities(tx, abilities)
}

// AddAbilities adds the abilities of a new channel.
func (channel *Channel) AddAbilities(tx *gorm.DB) error {
	if tx == nil {
		tx = DB
	}
	return addAbilitiesOf(tx, []Channel{*channel})
}

// UpdateAbilities makes the stored abilities of the channel those its groups,
// models, status, priority, weight and tag call for. With a tx, the caller has
// read and locked the channel in it.
func (channel *Channel) UpdateAbilities(tx *gorm.DB) error {
	if tx != nil {
		_, err := syncAbilities(tx, []*Channel{channel})
		return err
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		_, err := syncAbilities(tx, []*Channel{channel})
		return err
	})
}

// syncAbilities compares the stored abilities of channels with those they
// should have and writes only the differences: it deletes the rows of removed
// models and groups, updates the shared columns of a channel in one statement
// and inserts the missing rows. The channels are complete in the fields that
// decide on abilities, and tx holds their rows locked, so nobody else changes
// their abilities meanwhile.
func syncAbilities(tx *gorm.DB, channels []*Channel) (changed bool, err error) {
	if len(channels) == 0 {
		return false, nil
	}
	ids := make([]int, len(channels))
	for i, channel := range channels {
		ids[i] = channel.Id
	}
	var rows []Ability
	if err := tx.Where("channel_id IN ?", ids).Find(&rows).Error; err != nil {
		return false, err
	}
	stored := make(map[int][]*Ability, len(channels))
	for i := range rows {
		stored[rows[i].ChannelId] = append(stored[rows[i].ChannelId], &rows[i])
	}

	var gone abilityDeletion
	var emptied []int
	var missing []Ability
	outdated := map[abilityColumns][]int{}
	for _, channel := range channels {
		pairs := channel.abilityPairs()
		wanted := make(map[abilityPair]bool, len(pairs)) // pair -> has a row
		for _, pair := range pairs {
			wanted[pair] = false
		}
		template := channel.abilityFor(abilityPair{})
		columns, _ := template.columns()
		stale := false
		var unwanted []abilityPair
		for _, ability := range stored[channel.Id] {
			pair := abilityPair{group: ability.Group, model: ability.Model}
			if _, ok := wanted[pair]; !ok {
				unwanted = append(unwanted, pair)
				continue
			}
			wanted[pair] = true
			current, complete := ability.columns()
			stale = stale || !complete || current != columns
		}
		if len(unwanted) == len(stored[channel.Id]) && len(unwanted) > 0 {
			emptied = append(emptied, channel.Id)
		} else {
			for _, pair := range unwanted {
				gone.add(channel.Id, pair)
			}
		}
		if stale {
			outdated[columns] = append(outdated[columns], channel.Id)
		}
		for _, pair := range pairs {
			if !wanted[pair] {
				missing = append(missing, channel.abilityFor(pair))
			}
		}
	}

	// Deleted first: on MySQL a renamed model that differs in letter case only
	// has the primary key of the old one.
	if len(emptied) > 0 {
		if err := tx.Where("channel_id IN ?", emptied).Delete(&Ability{}).Error; err != nil {
			return false, err
		}
	}
	if err := gone.run(tx); err != nil {
		return false, err
	}
	for columns, ids := range outdated {
		if err := tx.Model(&Ability{}).Where("channel_id IN ?", ids).Updates(columns.updates()).Error; err != nil {
			return false, err
		}
	}
	if err := insertAbilities(tx, missing); err != nil {
		return false, err
	}
	return len(emptied) > 0 || len(gone.keys) > 0 || len(outdated) > 0 || len(missing) > 0, nil
}

// abilityDeletion collects abilities to delete, by channel and group.
type abilityDeletion struct {
	keys   []abilityDeletionKey
	models map[abilityDeletionKey][]string
}

type abilityDeletionKey struct {
	channelID int
	group     string
}

func (d *abilityDeletion) add(channelID int, pair abilityPair) {
	key := abilityDeletionKey{channelID: channelID, group: pair.group}
	if d.models == nil {
		d.models = map[abilityDeletionKey][]string{}
	}
	if len(d.models[key]) == 0 {
		d.keys = append(d.keys, key)
	}
	d.models[key] = append(d.models[key], pair.model)
}

// run deletes the collected abilities, up to about abilitiesPerInsert of them
// a statement.
func (d *abilityDeletion) run(tx *gorm.DB) error {
	var conditions []string
	var args []any
	size := 0
	flush := func() error {
		if len(conditions) == 0 {
			return nil
		}
		err := tx.Where(strings.Join(conditions, " OR "), args...).Delete(&Ability{}).Error
		conditions, args, size = nil, nil, 0
		return err
	}
	for _, key := range d.keys {
		for models := range slices.Chunk(d.models[key], abilitiesPerInsert) {
			conditions = append(conditions, "(channel_id = ? AND "+commonGroupCol+" = ? AND model IN ?)")
			args = append(args, key.channelID, key.group, models)
			if size += len(models); size >= abilitiesPerInsert {
				if err := flush(); err != nil {
					return err
				}
			}
		}
	}
	return flush()
}

// UpdateAbilityStatus enables or disables every ability of a channel.
func UpdateAbilityStatus(channelId int, status bool) error {
	return autocommit(DB).Model(&Ability{}).Where("channel_id = ?", channelId).Update("enabled", status).Error
}

var fixLock = sync.Mutex{}

// FixAbility makes the abilities of every channel those its row calls for and
// deletes those of channels that no longer exist, and returns how many
// channels were done and how many failed. It compares and writes the
// differences, in the parts of a batch, so requests served from the abilities
// table never find it empty; a channel whose abilities are right costs no
// write.
func FixAbility() (int, int, error) {
	lock := fixLock.TryLock()
	if !lock {
		return 0, 0, common.NewMessage("A repair task is already running. Please try again later")
	}
	defer fixLock.Unlock()

	all, err := readBatch(DB)
	if err != nil {
		return 0, 0, err
	}
	saved, failures := saveChannelBatches(all, batchChannel.abilities, func(tx *gorm.DB, ids []int) ([]int, error) {
		channels, err := lockChannelsForAbilities(tx, ids)
		if err != nil {
			return nil, err
		}
		changed, err := syncAbilities(tx, channels)
		if err != nil || !changed {
			return nil, err
		}
		return ids, nil
	}, func([]int) {})
	for _, failure := range failures {
		common.SysLog(common.LogText("Add abilities for channel %d failed: %s", failure.ID, failure.Err.Error()))
	}
	orphans, err := deleteAbilitiesOfMissingChannels()
	if err != nil {
		common.SysLog(common.LogText("Delete abilities failed: %s", err.Error()))
		return len(all) - len(failures), len(failures), err
	}
	if len(saved) == 0 {
		if orphans {
			BumpSyncTopic(SyncTopicChannels)
		}
		ReloadChannelCacheInBackground()
	}
	return len(all) - len(failures), len(failures), nil
}

// lockChannelsForAbilities reads the columns that decide on abilities and
// locks the rows.
func lockChannelsForAbilities(tx *gorm.DB, ids []int) ([]*Channel, error) {
	var channels []*Channel
	err := lockForUpdate(tx).Select("id", "status", "models", "group", "priority", "weight", "tag").
		Where("id IN ?", ids).Order("id").Find(&channels).Error
	return channels, err
}

func deleteAbilitiesOfMissingChannels() (deleted bool, err error) {
	var ids, existing []int
	if err := DB.Model(&Ability{}).Distinct().Pluck("channel_id", &ids).Error; err != nil {
		return false, err
	}
	// Read second: a channel added in between has both.
	if err := DB.Model(&Channel{}).Pluck("id", &existing).Error; err != nil {
		return false, err
	}
	known := make(map[int]struct{}, len(existing))
	for _, id := range existing {
		known[id] = struct{}{}
	}
	ids = slices.DeleteFunc(ids, func(id int) bool { _, ok := known[id]; return ok })
	for chunk := range slices.Chunk(ids, abilitiesPerInsert) {
		if err := autocommit(DB).Where("channel_id IN ?", chunk).Delete(&Ability{}).Error; err != nil {
			return deleted, err
		}
		deleted = true
	}
	return deleted, nil
}
