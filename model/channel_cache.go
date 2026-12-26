package model

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math/rand"
	"runtime/debug"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/dto"
	kitdto "github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
)

// The memory cache of the channels. The three maps change under
// channelSyncLock; a cached channel itself never does, it is replaced by a
// changed copy (but for the polling cursor, which has a lock of its own), so a
// request keeps reading the channel it was given.
var group2model2channels channelRoutes // enabled channels
var channelsIDM map[int]*Channel       // all channels include disabled
// channel2advancedCustomConfig caches parsed Advanced Custom (type 58) configs so
// path-aware selection avoids re-parsing JSON per request.
var channel2advancedCustomConfig map[int]*kitdto.AdvancedCustomConfig
var channelSyncLock sync.RWMutex

// channelRoutes lists the enabled channels that serve a model to a group, by
// descending priority and then by id.
type channelRoutes map[string]map[string][]int

// channelCacheReadLimit bounds the read of all channels: one connection that
// hangs would keep every later reload waiting.
const channelCacheReadLimit = 2 * time.Minute

// loadChannelCache reads all channels and puts them into the memory cache. The
// abilities are not read: they are made from the channels, and there are many
// times more of them. It runs through ReloadChannelCache, one at a time, so a
// load that read the database earlier never replaces a later one.
func loadChannelCache() error {
	if !common.MemoryCacheEnabled {
		channelCacheEffect{pricing: true, aliases: true}.follow()
		return nil
	}
	channelSyncLock.RLock()
	since := channelChangeCount
	channelSyncLock.RUnlock()
	ctx, cancel := context.WithTimeout(context.Background(), channelCacheReadLimit)
	defer cancel()
	// A failed query must not rebuild the cache from empty or partial data:
	// keep serving the previous cache until the next sync succeeds.
	var channels []*Channel
	if err := DB.WithContext(ctx).Order("id").Find(&channels).Error; err != nil {
		common.SysError(common.LogText("failed to load channels, keeping the previous channel cache: %s", err.Error()))
		return err
	}
	byID := make(map[int]*Channel, len(channels))
	configs := make(map[int]*kitdto.AdvancedCustomConfig)
	routes := make(channelRoutes)
	for _, channel := range channels {
		if channel.ChannelInfo.IsMultiKey {
			channel.Keys = channel.GetKeys()
		}
		byID[channel.Id] = channel
		if config := advancedCustomConfigOf(channel); config != nil {
			configs[channel.Id] = config
		}
		if channel.Status != common.ChannelStatusEnabled {
			continue
		}
		for _, pair := range channel.abilityPairs() {
			if routes[pair.group] == nil {
				routes[pair.group] = make(map[string][]int)
			}
			routes[pair.group][pair.model] = append(routes[pair.group][pair.model], channel.Id)
		}
	}
	for _, models := range routes {
		for _, ids := range models {
			// The ids were added in order; equal priorities keep it.
			slices.SortStableFunc(ids, func(a, b int) int { return cmp.Compare(byID[b].GetPriority(), byID[a].GetPriority()) })
		}
	}
	swapChannelCache(routes, byID, configs, routes.enabledModels(), since)
	// After the swap, so that a price list built from now on sees the new cache.
	channelCacheEffect{pricing: true, aliases: true}.follow()
	common.SysLog(common.LogText("channels synced from database"))
	return nil
}

// swapChannelCache installs a freshly loaded cache, together with what this
// node changed since the load began: its query may have read the database
// before the change. The enabled models snapshot changes under the same lock,
// so it always belongs to the routing table.
func swapChannelCache(routes channelRoutes, byID map[int]*Channel, configs map[int]*kitdto.AdvancedCustomConfig, enabledModels *enabledAbilityModels, since uint64) {
	channelSyncLock.Lock()
	defer channelSyncLock.Unlock()
	for id, channel := range byID {
		channel.keepPollingIndex(channelsIDM[id])
	}
	group2model2channels, channelsIDM, channel2advancedCustomConfig = routes, byID, configs
	enabledModelsSnapshot.Store(enabledModels)
	for id, changes := range recentChannelChanges {
		changes = slices.DeleteFunc(changes, func(change *channelChange) bool { return change.number <= since && !change.unstored })
		if len(changes) == 0 {
			delete(recentChannelChanges, id)
			continue
		}
		recentChannelChanges[id] = changes
		applyChannelChanges(id, changes)
	}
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
