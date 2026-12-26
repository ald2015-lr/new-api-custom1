package model

import (
	"cmp"
	"fmt"
	"runtime/debug"
	"slices"
	"sync"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	kitdto "github.com/QuantumNous/new-api/relaykit/dto"
)

// A save changes the channels it saved in the memory cache at once, as a
// reload would, and does not wait for the reload it asks for. A test compares
// the two.

// channelReload is one run of loadChannelCache that callers can wait for.
type channelReload struct {
	done     chan struct{}
	err      error
	panicked any
}

// channelReloads runs one reload at a time. A request that comes while one
// runs, which may have read the database already, gets the next one; all
// requests until that one starts share it.
var channelReloads struct {
	sync.Mutex
	running, next *channelReload
}

func requestChannelReload() *channelReload {
	channelReloads.Lock()
	defer channelReloads.Unlock()
	reload := &channelReload{done: make(chan struct{})}
	switch {
	case channelReloads.running == nil:
		channelReloads.running = reload
		go runChannelReloads(reload)
	case channelReloads.next == nil:
		channelReloads.next = reload
	}
	return cmp.Or(channelReloads.next, channelReloads.running)
}

func runChannelReloads(reload *channelReload) {
	for reload != nil {
		reload.run()
		channelReloads.Lock()
		finished := reload
		reload, channelReloads.next = channelReloads.next, nil
		channelReloads.running = reload
		channelReloads.Unlock()
		close(finished.done)
	}
}

func (reload *channelReload) run() {
	defer func() {
		if r := recover(); r != nil {
			reload.panicked = r
			reload.err = fmt.Errorf("channel cache reload panicked: %v", r)
			common.SysError(common.LogText("channel cache sync panicked, keeping the previous channel cache: %v\n%s", r, string(debug.Stack())))
		}
	}()
	reload.err = loadChannelCache()
}

// ReloadChannelCache reads all channels from the database into the memory
// cache and returns when a reload that began after the call has ended.
func ReloadChannelCache() error {
	reload := requestChannelReload()
	<-reload.done
	if reload.panicked != nil {
		panic(reload.panicked)
	}
	return reload.err
}

// ReloadChannelCacheInBackground asks for a reload and does not wait for it.
func ReloadChannelCacheInBackground() {
	requestChannelReload()
}

// WaitForChannelReloads returns once no reload runs or waits to. A reload that
// a save asked for outlives the save: tests wait for it before they replace
// the database it reads.
func WaitForChannelReloads() {
	for {
		channelReloads.Lock()
		reload := cmp.Or(channelReloads.next, channelReloads.running)
		channelReloads.Unlock()
		if reload == nil {
			return
		}
		<-reload.done
	}
}

// InitChannelCache is ReloadChannelCache for callers that go on with the
// previous cache when the database cannot be read; the failure is logged.
func InitChannelCache() {
	_ = ReloadChannelCache()
}

// channelChange is a change this node made to a cached channel: the whole
// channel as the database then held it, nil when it was deleted, or with edit
// only some fields of whatever the cache holds. A reload applies the changes
// made since it began to what it read. The fields that an edit leaves alone are
// those of the row just read, which another node may have changed: a copy of
// the cached channel must never replace it.
type channelChange struct {
	number  uint64
	channel *Channel
	config  *kitdto.AdvancedCustomConfig
	// edit must replace what a field points to, not write into it.
	edit func(channel *Channel)
	// unstored marks an edit that is not in the database yet: every row read
	// meanwhile needs it.
	unstored bool
}

// Both change under channelSyncLock.
var (
	recentChannelChanges = map[int][]*channelChange{}
	channelChangeCount   uint64
)

// on returns what change makes of a cached channel, nil when there is none.
func (change *channelChange) on(channel *Channel, config *kitdto.AdvancedCustomConfig) (*Channel, *kitdto.AdvancedCustomConfig) {
	if change.edit == nil {
		return change.channel, change.config
	}
	if channel == nil {
		return nil, nil
	}
	edited := channel.editableCopy()
	change.edit(edited)
	// No edit changes the type or the settings.
	return edited, config
}

// advancedCustomConfigOf is the parsed config of an Advanced Custom channel,
// nil for any other channel.
func advancedCustomConfigOf(channel *Channel) *kitdto.AdvancedCustomConfig {
	if channel == nil || channel.Type != constant.ChannelTypeAdvancedCustom {
		return nil
	}
	return channel.GetOtherSettings().AdvancedCustom
}

// keepPollingIndex takes over the polling cursor of the cached channel that
// channel replaces.
func (channel *Channel) keepPollingIndex(previous *Channel) {
	if previous == nil {
		return
	}
	info, old := &channel.ChannelInfo, &previous.ChannelInfo
	if info.IsMultiKey && info.MultiKeyMode == constant.MultiKeyModePolling && old.IsMultiKey && old.MultiKeyMode == constant.MultiKeyModePolling {
		info.MultiKeyPollingIndex = old.MultiKeyPollingIndex
	}
}

// publishChannels puts channels, complete as the database now holds them,
// into the memory cache and takes the deleted ids out.
func publishChannels(channels []*Channel, deleted []int) {
	if !common.MemoryCacheEnabled {
		channelCacheEffect{pricing: true, aliases: true}.follow()
		return
	}
	changes := make(map[int]*channelChange, len(channels)+len(deleted))
	for _, channel := range channels {
		published := *channel
		published.Keys = nil
		if published.ChannelInfo.IsMultiKey {
			published.Keys = published.GetKeys()
		}
		changes[channel.Id] = &channelChange{channel: &published, config: advancedCustomConfigOf(&published)}
	}
	for _, id := range deleted {
		changes[id] = &channelChange{}
	}
	channelSyncLock.Lock()
	effect := putChannelChanges(changes)
	channelSyncLock.Unlock()
	effect.follow()
}

// changeCachedChannels makes edit change some fields of the cached channels
// ids. edit must replace what a field points to, not write into it.
func changeCachedChannels(ids []int, edit func(channel *Channel)) {
	if !common.MemoryCacheEnabled {
		if len(ids) > 0 {
			channelCacheEffect{pricing: true, aliases: true}.follow()
		}
		return
	}
	changes := make(map[int]*channelChange, len(ids))
	for _, id := range ids {
		changes[id] = &channelChange{edit: edit}
	}
	channelSyncLock.Lock()
	effect := putChannelChanges(changes)
	channelSyncLock.Unlock()
	effect.follow()
}

// disableCachedChannel takes the channel, or the key usingKey of a multi-key
// channel, out of the memory cache for an automatic disable, before the
// database has it. needed tells whether the database must be asked: not when an
// administrator disabled the channel, when it or the key is off already (a
// failing channel fails many requests at once) or when it is gone. The caller
// then ends the change with settle.
func disableCachedChannel(id int, usingKey, reason string) (needed bool, change *channelChange) {
	if !common.MemoryCacheEnabled {
		return true, nil
	}
	change = &channelChange{unstored: true, edit: func(channel *Channel) {
		if channel.Status == common.ChannelStatusEnabled {
			channel.changeStatusAutomatically(usingKey, common.ChannelStatusAutoDisabled, reason)
		}
	}}
	channelSyncLock.Lock()
	cached, ok := channelsIDM[id]
	if !ok || cached.Status != common.ChannelStatusEnabled {
		channelSyncLock.Unlock()
		return false, nil
	}
	if cached.ChannelInfo.IsMultiKey && usingKey != "" {
		// A key that is not here can be in the row that a reload reads: the
		// database may hold newer keys than this node.
		if index := slices.Index(cached.GetKeys(), usingKey); index >= 0 {
			if status, off := cached.ChannelInfo.MultiKeyStatusList[index]; off && status != common.ChannelStatusEnabled {
				channelSyncLock.Unlock()
				return false, nil
			}
		}
	}
	effect := putChannelChanges(map[int]*channelChange{id: change})
	channelSyncLock.Unlock()
	effect.follow()
	return true, change
}

// settle ends an unstored change of the cached channel id. When it is stored,
// a reload that may have read the row before that applies it too; otherwise the
// next reload brings back what the database holds.
func (change *channelChange) settle(id int, stored bool) {
	if change == nil {
		return
	}
	channelSyncLock.Lock()
	defer channelSyncLock.Unlock()
	change.unstored = false
	if stored {
		channelChangeCount++
		change.number = channelChangeCount
		return
	}
	recentChannelChanges[id] = slices.DeleteFunc(recentChannelChanges[id], func(other *channelChange) bool { return other == change })
}

// channelCacheEffect is what else follows from a change of the cache.
type channelCacheEffect struct{ pricing, aliases bool }

func (effect channelCacheEffect) follow() {
	if effect.aliases {
		rebuildTaskAliasView()
	}
	if effect.pricing {
		InvalidatePricingCache()
	}
}

// putChannelChanges applies changes to the loaded cache and remembers them for
// a reload under way. The caller holds channelSyncLock.
func putChannelChanges(changes map[int]*channelChange) channelCacheEffect {
	var effect channelCacheEffect
	if channelsIDM == nil {
		// Never loaded: the first load that succeeds reads the change.
		return effect
	}
	channelChangeCount++
	for id, change := range changes {
		change.number = channelChangeCount
		pending := []*channelChange{change}
		if change.edit == nil {
			// The whole channel makes up for every stored change before it.
			recentChannelChanges[id] = append(pending, slices.DeleteFunc(recentChannelChanges[id], func(earlier *channelChange) bool { return !earlier.unstored })...)
			pending = recentChannelChanges[id]
		} else {
			recentChannelChanges[id] = append(recentChannelChanges[id], change)
		}
		before := channelsIDM[id]
		applyChannelChanges(id, pending)
		after := channelsIDM[id]
		effect.pricing = effect.pricing || !samePricingSource(before, after)
		effect.aliases = effect.aliases || before.mapsModels() || after.mapsModels()
	}
	return effect
}

// applyChannelChanges makes changes, in their order, to the cached channel id.
// The caller holds channelSyncLock.
func applyChannelChanges(id int, changes []*channelChange) {
	channel, config := channelsIDM[id], channel2advancedCustomConfig[id]
	for _, change := range changes {
		channel, config = change.on(channel, config)
	}
	if channel != channelsIDM[id] {
		putCachedChannel(id, channel, config)
	}
}

// samePricingSource tells that the price list says the same of both channels.
func samePricingSource(a, b *Channel) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Type == b.Type && a.Status == b.Status && a.Models == b.Models && a.Group == b.Group &&
		a.GetModelMapping() == b.GetModelMapping() && a.OtherSettings == b.OtherSettings && equalPointees(a.Setting, b.Setting)
}

func (channel *Channel) mapsModels() bool {
	if channel == nil {
		return false
	}
	mapping := channel.GetModelMapping()
	return mapping != "" && mapping != "{}"
}

func equalPointees[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// putCachedChannel replaces the cached channel id, or removes it when channel
// is nil, and updates everything a reload would make from it: the routing
// table, the lists of enabled models and the parsed config. The caller holds
// channelSyncLock.
func putCachedChannel(id int, channel *Channel, config *kitdto.AdvancedCustomConfig) {
	served := map[string]map[string]bool{} // group -> model -> still served
	touch := func(pair abilityPair) {
		if served[pair.group] == nil {
			served[pair.group] = map[string]bool{}
		}
		served[pair.group][pair.model] = len(group2model2channels[pair.group][pair.model]) > 0
	}
	before := channelsIDM[id]
	if before != nil && before.Status == common.ChannelStatusEnabled {
		for _, pair := range before.abilityPairs() {
			group2model2channels.remove(pair, id)
			touch(pair)
		}
	}
	delete(channelsIDM, id)
	delete(channel2advancedCustomConfig, id)
	if channel != nil {
		channel.keepPollingIndex(before)
		channelsIDM[id] = channel
		if config != nil {
			channel2advancedCustomConfig[id] = config
		}
		if channel.Status == common.ChannelStatusEnabled {
			for _, pair := range channel.abilityPairs() {
				group2model2channels.add(pair, id)
				touch(pair)
			}
		}
	}
	if snapshot := enabledModelsSnapshot.Load(); snapshot != nil {
		enabledModelsSnapshot.Store(snapshot.with(served, func(model string) bool {
			for _, models := range group2model2channels {
				if len(models[model]) > 0 {
					return true
				}
			}
			return false
		}))
	}
}

// remove takes the channel out of the routes of pair. A pair without a channel
// and a group without a pair have no entry, as after a reload.
func (routes channelRoutes) remove(pair abilityPair, id int) {
	models := routes[pair.group]
	index := slices.Index(models[pair.model], id)
	if index < 0 {
		return
	}
	if ids := slices.Delete(models[pair.model], index, index+1); len(ids) > 0 {
		models[pair.model] = ids
		return
	}
	delete(models, pair.model)
	if len(models) == 0 {
		delete(routes, pair.group)
	}
}

// add puts the cached channel id into the routes of pair, in their order.
func (routes channelRoutes) add(pair abilityPair, id int) {
	if routes[pair.group] == nil {
		routes[pair.group] = map[string][]int{}
	}
	ids := routes[pair.group][pair.model]
	index, found := slices.BinarySearchFunc(ids, id, func(other, id int) int {
		return cmp.Or(cmp.Compare(channelsIDM[id].GetPriority(), channelsIDM[other].GetPriority()), cmp.Compare(other, id))
	})
	if !found {
		routes[pair.group][pair.model] = slices.Insert(ids, index, id)
	}
}

// CacheUpdateChannelStatus changes the status of a cached channel only.
func CacheUpdateChannelStatus(id int, status int) {
	if !common.MemoryCacheEnabled {
		return
	}
	changeCachedChannels([]int{id}, func(channel *Channel) { channel.Status = status })
}

// CacheUpdateChannel puts a complete channel into the memory cache.
func CacheUpdateChannel(channel *Channel) {
	if channel == nil || !common.MemoryCacheEnabled {
		return
	}
	channelSyncLock.Lock()
	if channelsIDM == nil {
		group2model2channels, channelsIDM = channelRoutes{}, map[int]*Channel{}
		channel2advancedCustomConfig = map[int]*kitdto.AdvancedCustomConfig{}
		enabledModelsSnapshot.Store(group2model2channels.enabledModels())
	}
	channelSyncLock.Unlock()
	publishChannels([]*Channel{channel}, nil)
}
