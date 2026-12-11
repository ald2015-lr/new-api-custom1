package model

import (
	"errors"
	"fmt"
	"math/rand"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/logger"
	kitdto "github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/setting/ratio_setting"

	"gorm.io/gorm/clause"
)

var group2model2channels map[string]map[string][]int // enabled channel
var channelsIDM map[int]*Channel                     // all channels include disabled
// channel2advancedCustomConfig caches parsed Advanced Custom (type 58) configs so
// path-aware selection avoids re-parsing JSON per request. Refreshed on full sync.
var channel2advancedCustomConfig map[int]*kitdto.AdvancedCustomConfig
var channelSyncLock sync.RWMutex

// abilityPrimaryKeyOrder orders abilities by their primary key (group, model,
// channel_id).
var abilityPrimaryKeyOrder = clause.OrderBy{Columns: []clause.OrderByColumn{
	{Column: clause.Column{Name: "group"}},
	{Column: clause.Column{Name: "model"}},
	{Column: clause.Column{Name: "channel_id"}},
}}

// channelCacheReloadLock runs one channel cache reload at a time, so a reload
// that read the database earlier never publishes over a later one.
var channelCacheReloadLock sync.Mutex

func InitChannelCache() {
	channelCacheReloadLock.Lock()
	defer channelCacheReloadLock.Unlock()
	if !common.MemoryCacheEnabled {
		InvalidatePricingCache()
		rebuildTaskAliasView()
		return
	}
	newChannelId2channel := make(map[int]*Channel)
	newChannel2advancedCustomConfig := make(map[int]*kitdto.AdvancedCustomConfig)
	// A failed query must not rebuild the cache from empty or partial data:
	// keep serving the previous cache until the next sync succeeds.
	var channels []*Channel
	if err := DB.Find(&channels).Error; err != nil {
		common.SysError(common.LogText("failed to load channels, keeping the previous channel cache: %s", err.Error()))
		return
	}
	for _, channel := range channels {
		newChannelId2channel[channel.Id] = channel
		if channel.Type == constant.ChannelTypeAdvancedCustom {
			if config := channel.GetOtherSettings().AdvancedCustom; config != nil {
				newChannel2advancedCustomConfig[channel.Id] = config
			}
		}
	}
	// In primary key order, the order GetGroupEnabledModels' DISTINCT walks
	// them in, so the per-group model lists of the snapshot below come out in
	// the order that query returns them. The dialect quotes the columns.
	var abilities []*Ability
	if err := DB.Order(abilityPrimaryKeyOrder).Find(&abilities).Error; err != nil {
		common.SysError(common.LogText("failed to load abilities, keeping the previous channel cache: %s", err.Error()))
		return
	}
	groups := make(map[string]bool)
	for _, ability := range abilities {
		groups[ability.Group] = true
	}
	newGroup2model2channels := make(map[string]map[string][]int)
	for group := range groups {
		newGroup2model2channels[group] = make(map[string][]int)
	}
	for _, channel := range channels {
		if channel.Status != common.ChannelStatusEnabled {
			continue // skip disabled channels
		}
		groups := strings.SplitSeq(channel.Group, ",")
		for group := range groups {
			// The channels and abilities are read separately, so a channel
			// can carry a group no ability lists yet (edited in between).
			if newGroup2model2channels[group] == nil {
				newGroup2model2channels[group] = make(map[string][]int)
			}
			models := channel.GetModels()
			for _, model := range models {
				if _, ok := newGroup2model2channels[group][model]; !ok {
					newGroup2model2channels[group][model] = make([]int, 0)
				}
				newGroup2model2channels[group][model] = append(newGroup2model2channels[group][model], channel.Id)
			}
		}
	}

	// sort by priority
	for group, model2channels := range newGroup2model2channels {
		for model, channels := range model2channels {
			sort.Slice(channels, func(i, j int) bool {
				return newChannelId2channel[channels[i]].GetPriority() > newChannelId2channel[channels[j]].GetPriority()
			})
			newGroup2model2channels[group][model] = channels
		}
	}

	swapChannelCache(newGroup2model2channels, newChannelId2channel, newChannel2advancedCustomConfig, buildEnabledAbilityModels(abilities))
	// Lock ordering: InvalidatePricingCache acquires updatePricingLock, and
	// GetPricing (holding updatePricingLock) nests channelSyncLock.RLock via
	// loadPricingAdvancedCustomConfigs. channelSyncLock MUST be released before
	// invalidating the pricing cache, otherwise the reversed order deadlocks.
	InvalidatePricingCache()
	rebuildTaskAliasView()
	common.SysLog(common.LogText("channels synced from database"))
}

// swapChannelCache installs a freshly built cache. The deferred unlock keeps
// channelSyncLock from staying held if anything here panics. The enabled
// models snapshot changes under the same lock, so CacheUpdateChannelStatus
// always prunes the snapshot that belongs to the routing table it changes.
func swapChannelCache(newGroup2model2channels map[string]map[string][]int, newChannelId2channel map[int]*Channel, newChannel2advancedCustomConfig map[int]*kitdto.AdvancedCustomConfig, enabledModels *enabledAbilityModels) {
	channelSyncLock.Lock()
	defer channelSyncLock.Unlock()
	group2model2channels = newGroup2model2channels
	enabledModelsSnapshot.Store(enabledModels)
	//channelsIDM = newChannelId2channel
	for i, channel := range newChannelId2channel {
		if channel.ChannelInfo.IsMultiKey {
			channel.Keys = channel.GetKeys()
			if channel.ChannelInfo.MultiKeyMode == constant.MultiKeyModePolling {
				if oldChannel, ok := channelsIDM[i]; ok {
					// 存在旧的渠道，如果是多key且轮询，保留轮询索引信息
					if oldChannel.ChannelInfo.IsMultiKey && oldChannel.ChannelInfo.MultiKeyMode == constant.MultiKeyModePolling {
						channel.ChannelInfo.MultiKeyPollingIndex = oldChannel.ChannelInfo.MultiKeyPollingIndex
					}
				}
			}
		}
	}
	channelsIDM = newChannelId2channel
	channel2advancedCustomConfig = newChannel2advancedCustomConfig
}

func SyncChannelCache(frequency int) {
	for {
		time.Sleep(time.Duration(frequency) * time.Second)
		common.SysLog(common.LogText("syncing channels from database"))
		syncChannelCacheOnce(InitChannelCache)
	}
}

// syncChannelCacheOnce runs one periodic sync. A panic is logged and the
// previous cache stays in use: this loop runs in its own goroutine, where an
// unrecovered panic would exit the whole process.
func syncChannelCacheOnce(sync func()) {
	defer func() {
		if r := recover(); r != nil {
			common.SysError(common.LogText("channel cache sync panicked, keeping the previous channel cache: %v\n%s", r, string(debug.Stack())))
		}
	}()
	sync()
}

// GetRandomSatisfiedChannel picks a channel of the retry-th priority tier
// for model. tried are the channels the request already tried: a Gemini
// channel in free key mode among them keeps its tier once it cannot serve the
// model any more (see dropGeminiFreeKeyExhaustedChannels).
func GetRandomSatisfiedChannel(
	group string,
	model string,
	retry int,
	filters []dto.ChannelFilter,
	tried ...int,
) (*Channel, error) {
	// if memory cache is disabled, get channel directly from database
	if !common.MemoryCacheEnabled {
		return GetChannel(group, model, retry, filters, tried...)
	}

	channelSyncLock.RLock()
	defer channelSyncLock.RUnlock()

	// First, try to find channels with the exact model name.
	channels, _ := filterCandidateIDs(group2model2channels[group][model], model, filters)
	channels, quotaExhausted := dropQuotaExhaustedChannels(channels)

	// If no channels found, try to find channels with the normalized model name.
	if len(channels) == 0 {
		normalizedModel := ratio_setting.RoutingMatchModelName(model)
		channels, _ = filterCandidateIDs(group2model2channels[group][normalizedModel], model, filters)
		var normalizedExhausted *ChannelQuotaExhaustedError
		channels, normalizedExhausted = dropQuotaExhaustedChannels(channels)
		if quotaExhausted == nil {
			quotaExhausted = normalizedExhausted
		}
	}

	if len(channels) == 0 {
		if quotaExhausted != nil {
			return nil, quotaExhausted
		}
		return nil, nil
	}
	channels, freeKeyExhausted := dropGeminiFreeKeyExhaustedChannels(channels, model, tried)

	if len(channels) == 1 {
		if channel, ok := channelsIDM[channels[0]]; ok {
			return channel, nil
		}
		return nil, fmt.Errorf("database consistency error: channel #%d does not exist, please contact the administrator", channels[0])
	}

	uniquePriorities := make(map[int]bool)
	for _, channelId := range channels {
		if channel, ok := channelsIDM[channelId]; ok {
			uniquePriorities[int(channel.GetPriority())] = true
		} else {
			return nil, fmt.Errorf("database consistency error: channel #%d does not exist, please contact the administrator", channelId)
		}
	}
	var sortedUniquePriorities []int
	for priority := range uniquePriorities {
		sortedUniquePriorities = append(sortedUniquePriorities, priority)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(sortedUniquePriorities)))

	if retry >= len(uniquePriorities) {
		retry = len(uniquePriorities) - 1
	}
	targetPriority := int64(sortedUniquePriorities[retry])

	// A free key channel the request tried and exhausted keeps its tier but
	// is chosen only when nothing else in the tier is left.
	candidates := channels
	if len(freeKeyExhausted) > 0 {
		var withRoom []int
		for _, channelId := range channels {
			if channel, ok := channelsIDM[channelId]; ok && channel.GetPriority() == targetPriority && !freeKeyExhausted[channelId] {
				withRoom = append(withRoom, channelId)
			}
		}
		if len(withRoom) > 0 {
			candidates = withRoom
		}
	}

	// get the priority for the given retry number
	var sumWeight = 0
	var targetChannels []*Channel
	for _, channelId := range candidates {
		if channel, ok := channelsIDM[channelId]; ok {
			if channel.GetPriority() == targetPriority {
				sumWeight += channel.GetWeight()
				targetChannels = append(targetChannels, channel)
			}
		} else {
			return nil, fmt.Errorf("database consistency error: channel #%d does not exist, please contact the administrator", channelId)
		}
	}

	if len(targetChannels) == 0 {
		return nil, errors.New(fmt.Sprintf("no channel found, group: %s, model: %s, priority: %d", group, model, targetPriority))
	}

	// smoothing factor and adjustment
	smoothingFactor := 1
	smoothingAdjustment := 0

	if sumWeight == 0 {
		// when all channels have weight 0, set sumWeight to the number of channels and set smoothing adjustment to 100
		// each channel's effective weight = 100
		sumWeight = len(targetChannels) * 100
		smoothingAdjustment = 100
	} else if sumWeight/len(targetChannels) < 10 {
		// when the average weight is less than 10, set smoothing factor to 100
		smoothingFactor = 100
	}

	// Calculate the total weight of all channels up to endIdx
	totalWeight := sumWeight * smoothingFactor

	// Generate a random value in the range [0, totalWeight)
	randomWeight := rand.Intn(totalWeight)

	// Find a channel based on its weight
	for _, channel := range targetChannels {
		randomWeight -= channel.GetWeight()*smoothingFactor + smoothingAdjustment
		if randomWeight < 0 {
			return channel, nil
		}
	}
	// return null if no channel is not found
	return nil, errors.New("channel not found")
}

// CacheGetGroupModelChannelIDs returns a copy of the enabled channel ids
// that serve model to group in the memory channel cache, in the cache's
// order; false when the memory cache is off or not loaded, so the caller
// reads the abilities instead. (Fork addition: keep it when merging
// upstream; the model audit console reads it.)
func CacheGetGroupModelChannelIDs(group, model string) ([]int, bool) {
	if !common.MemoryCacheEnabled {
		return nil, false
	}
	channelSyncLock.RLock()
	defer channelSyncLock.RUnlock()
	if group2model2channels == nil {
		return nil, false
	}
	return slices.Clone(group2model2channels[group][model]), true
}

func CacheGetChannel(id int) (*Channel, error) {
	if !common.MemoryCacheEnabled {
		return GetChannelById(id, true)
	}
	channelSyncLock.RLock()
	defer channelSyncLock.RUnlock()

	c, ok := channelsIDM[id]
	if !ok {
		return nil, fmt.Errorf("channel #%d no longer exists", id)
	}
	return c, nil
}

func CacheGetChannelInfo(id int) (*ChannelInfo, error) {
	if !common.MemoryCacheEnabled {
		channel, err := GetChannelById(id, true)
		if err != nil {
			return nil, err
		}
		return &channel.ChannelInfo, nil
	}
	channelSyncLock.RLock()
	defer channelSyncLock.RUnlock()

	c, ok := channelsIDM[id]
	if !ok {
		return nil, fmt.Errorf("channel #%d no longer exists", id)
	}
	return &c.ChannelInfo, nil
}

func CacheUpdateChannelStatus(id int, status int) {
	if !common.MemoryCacheEnabled {
		return
	}
	channelSyncLock.Lock()
	defer channelSyncLock.Unlock()
	if channel, ok := channelsIDM[id]; ok {
		channel.Status = status
	}
	if status != common.ChannelStatusEnabled {
		// delete the channel from group2model2channels
		unserved := make(map[string]map[string]bool) // group -> models left without an enabled channel
		for group, model2channels := range group2model2channels {
			for model, channels := range model2channels {
				for i, channelId := range channels {
					if channelId == id {
						// remove the channel from the slice
						group2model2channels[group][model] = append(channels[:i], channels[i+1:]...)
						if len(group2model2channels[group][model]) == 0 {
							if unserved[group] == nil {
								unserved[group] = make(map[string]bool)
							}
							unserved[group][model] = true
						}
						break
					}
				}
			}
		}
		// The abilities queries stop listing these models once the channel's
		// abilities are disabled; an automatic disable reloads the cache only
		// at the next periodic sync. Re-enabling waits for a reload, as the
		// routing table does.
		if snapshot := enabledModelsSnapshot.Load(); snapshot != nil && len(unserved) > 0 {
			enabledModelsSnapshot.Store(snapshot.withoutUnservedModels(unserved))
		}
	}
}

func CacheUpdateChannel(channel *Channel) {
	if !common.MemoryCacheEnabled {
		return
	}
	channelSyncLock.Lock()
	if channel == nil {
		channelSyncLock.Unlock()
		return
	}

	if channelsIDM == nil {
		channelsIDM = make(map[int]*Channel)
	}
	if oldChannel, ok := channelsIDM[channel.Id]; ok {
		logger.LogDebug(nil, "CacheUpdateChannel before: id=%d, name=%s, status=%d, polling_index=%d", channel.Id, channel.Name, channel.Status, oldChannel.ChannelInfo.MultiKeyPollingIndex)
	}
	channelsIDM[channel.Id] = channel
	if channel2advancedCustomConfig == nil {
		channel2advancedCustomConfig = make(map[int]*kitdto.AdvancedCustomConfig)
	}
	delete(channel2advancedCustomConfig, channel.Id)
	if channel.Type == constant.ChannelTypeAdvancedCustom {
		if config := channel.GetOtherSettings().AdvancedCustom; config != nil {
			channel2advancedCustomConfig[channel.Id] = config
		}
	}
	logger.LogDebug(nil, "CacheUpdateChannel after: id=%d, name=%s, status=%d, polling_index=%d", channel.Id, channel.Name, channel.Status, channel.ChannelInfo.MultiKeyPollingIndex)
	// Lock ordering: do NOT hold channelSyncLock while calling
	// InvalidatePricingCache. GetPricing acquires updatePricingLock first and then
	// channelSyncLock.RLock (via loadPricingAdvancedCustomConfigs); acquiring
	// updatePricingLock while holding channelSyncLock would be an AB-BA deadlock.
	channelSyncLock.Unlock()
	InvalidatePricingCache()
}
