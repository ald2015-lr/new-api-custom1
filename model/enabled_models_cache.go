package model

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/QuantumNous/new-api/common"
)

// enabledAbilityModels holds what GetGroupEnabledModels returns for every group
// and what GetEnabledModels returns, made from the routing table of the memory
// channel cache: a model is listed when an enabled channel serves it. The lists
// are in the order of compareModelNames. Snapshots are shared and never change.
type enabledAbilityModels struct {
	byGroup map[string][]string
	all     []string
}

var enabledModelsSnapshot atomic.Pointer[enabledAbilityModels]

// compareModelNames orders model names as the database orders the primary key
// of abilities, the order in which GetGroupEnabledModels lists them: by bytes
// on SQLite; on MySQL without regard to letter case, punctuation before digits
// and digits before letters. PostgreSQL gives that query no defined order and
// gets the same one as MySQL.
func compareModelNames(a, b string) int {
	if !common.UsingMainDatabase(common.DatabaseTypeSQLite) {
		for i := range min(len(a), len(b)) {
			if a[i] == b[i] {
				continue
			}
			if order := cmp.Compare(modelNameByteOrder[a[i]], modelNameByteOrder[b[i]]); order != 0 {
				return order
			}
		}
		if order := cmp.Compare(len(a), len(b)); order != 0 {
			return order
		}
	}
	return strings.Compare(a, b)
}

// modelNameByteOrder gives letters of both cases the same place and the
// punctuation of model names the places it has in Unicode's collation order.
var modelNameByteOrder = func() (order [256]int) {
	for i := range order {
		order[i] = 1000 + i
	}
	for i, c := range []byte(" _-,;:!?.'\"()[]{}@*/\\&#%`^+<=>|~$") {
		order[c] = i
	}
	for i := range 10 {
		order['0'+i] = 100 + i
	}
	for i := range 26 {
		order['a'+i], order['A'+i] = 200+i, 200+i
	}
	return order
}()

// enabledModels lists the models of the routing table, per group and over all
// groups.
func (routes channelRoutes) enabledModels() *enabledAbilityModels {
	snapshot := &enabledAbilityModels{byGroup: make(map[string][]string, len(routes))}
	names := map[string]struct{}{}
	for group, models := range routes {
		snapshot.byGroup[group] = slices.SortedFunc(maps.Keys(models), compareModelNames)
		for model := range models {
			names[model] = struct{}{}
		}
	}
	snapshot.all = slices.SortedFunc(maps.Keys(names), compareModelNames)
	return snapshot
}

// with is the snapshot after the models of served changed: group -> model ->
// whether an enabled channel serves it now. servedAnywhere tells it for all
// groups.
func (s *enabledAbilityModels) with(served map[string]map[string]bool, servedAnywhere func(model string) bool) *enabledAbilityModels {
	next := enabledAbilityModels{byGroup: s.byGroup, all: s.all}
	cloned := false
	overall := map[string]bool{}
	for group, models := range served {
		changed := map[string]bool{}
		for model, isServed := range models {
			if _, listed := slices.BinarySearchFunc(s.byGroup[group], model, compareModelNames); listed != isServed {
				changed[model] = isServed
				overall[model] = true
			}
		}
		if len(changed) == 0 {
			continue
		}
		if !cloned {
			next.byGroup, cloned = maps.Clone(s.byGroup), true
		}
		if names := mergeModelNames(s.byGroup[group], changed); len(names) > 0 {
			next.byGroup[group] = names
		} else {
			delete(next.byGroup, group)
		}
	}
	for model := range overall {
		_, listed := slices.BinarySearchFunc(s.all, model, compareModelNames)
		if overall[model] = servedAnywhere(model); overall[model] == listed {
			delete(overall, model)
		}
	}
	if len(overall) > 0 {
		next.all = mergeModelNames(s.all, overall)
	}
	return &next
}

// mergeModelNames is the sorted list with the names that changed: added when
// changed says true, removed otherwise.
func mergeModelNames(list []string, changed map[string]bool) []string {
	merged := make([]string, 0, len(list)+len(changed))
	for _, name := range list {
		if keep, ok := changed[name]; !ok || keep {
			merged = append(merged, name)
		}
	}
	for name, add := range changed {
		if add {
			merged = append(merged, name)
		}
	}
	slices.SortFunc(merged, compareModelNames)
	return merged
}

// cachedEnabledModels returns the snapshot while the memory cache is on and
// loaded, nil otherwise.
func cachedEnabledModels() *enabledAbilityModels {
	if !common.MemoryCacheEnabled {
		return nil
	}
	return enabledModelsSnapshot.Load()
}

// GetGroupEnabledModelsCached is GetGroupEnabledModels served from the memory
// channel cache while it is on, without a query per group: the same list as of
// the last channel cache reload and this node's changes since. While the
// memory cache is off it reads the database.
func GetGroupEnabledModelsCached(group string) []string {
	if snapshot := cachedEnabledModels(); snapshot != nil {
		return slices.Clone(snapshot.byGroup[group])
	}
	return GetGroupEnabledModels(group)
}

// GetEnabledModelsCached is GetEnabledModels served from the memory channel
// cache while it is on, like GetGroupEnabledModelsCached.
func GetEnabledModelsCached() []string {
	if snapshot := cachedEnabledModels(); snapshot != nil {
		return slices.Clone(snapshot.all)
	}
	return GetEnabledModels()
}
