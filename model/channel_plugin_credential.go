package model

import (
	"context"
	"errors"
	"sync"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/relaykit/dto"

	"gorm.io/gorm"
)

// Fixed reasons the host records when it disables a task plugin channel, or
// one of its keys, for a credential only a login can restore. A successful
// login re-enables what was disabled for one of them; a manual disable stays.
const (
	ChannelStatusReasonPluginLoginRequired = "Plugin credential login required"
	ChannelStatusReasonPluginNeedsLogin    = "Plugin credential needs a new login"
)

// ErrChannelKeyChanged reports a channel key that changed while a read of the
// plugin's upstream was under way.
var ErrChannelKeyChanged = errors.New("channel key changed during the credential update")

// PluginReadSnapshot loads the selected channel's keys and their statuses
// together, from the database: the memory cache can lag a credential refresh on
// another node. Only the authorized binding may be used.
func (candidate *Channel) PluginReadSnapshot(ctx context.Context) (*Channel, error) {
	var channel Channel
	if err := DB.WithContext(ctx).First(&channel, "id = ?", candidate.Id).Error; err != nil {
		return nil, err
	}
	if channel.Type != constant.ChannelTypeTaskPlugin || channel.Status != common.ChannelStatusEnabled ||
		channel.Setting == nil || candidate.Setting == nil || *channel.Setting != *candidate.Setting ||
		channel.OtherSettings != candidate.OtherSettings || channel.GetBaseURL() != candidate.GetBaseURL() ||
		channel.Group != candidate.Group || channel.Models != candidate.Models {
		return nil, errors.New("plugin channel changed during read")
	}
	return &channel, nil
}

// SQLite serves one node, so process locks stand in for its row locks.
var (
	sqliteChannelKeyLocks sync.Map // channel id -> *sync.Mutex
	sqlitePluginLoginLock sync.Mutex
)

func sqliteChannelKeyLock(channelID int) *sync.Mutex {
	lock, _ := sqliteChannelKeyLocks.LoadOrStore(channelID, &sync.Mutex{})
	return lock.(*sync.Mutex)
}

// UpdateChannelLocked lets update change a channel's key while no other node
// or goroutine can: MySQL and PostgreSQL hold the channel row lock across
// update, and SQLite holds a process lock. update may run more than once (see
// runSave), so it sets every variable it fills in anew, and must not wait on
// the network or use DB.
// Every write of a channel's key goes through here, SaveChannelEdit,
// UpdateTaskPluginChannelLocked or UpdateScheduledChannelLocked, which take the
// same locks. So the key update reads is the stored one, never a copy a refresh
// has replaced since.
// update receives the stored channel and may change its Key, Status,
// OtherInfo and ChannelInfo; the changed ones are written together, with the
// abilities a new status changes. The stored channel afterwards is returned
// and published to this node's channel cache.
func UpdateChannelLocked(channelID int, update func(channel *Channel) error) (*Channel, error) {
	return UpdateChannelLockedAs(channelID, "", update)
}

// UpdateChannelLockedAs is UpdateChannelLocked for a save that has a name, see
// FindChannelSave.
func UpdateChannelLockedAs(channelID int, saveID string, update func(channel *Channel) error) (*Channel, error) {
	saved, err := channelSave{id: channelID, saveID: saveID, change: func(stored *Channel) (bool, error) {
		return true, update(stored)
	}}.run(context.Background())
	if err != nil {
		return nil, err
	}
	saved.publish()
	return saved.after, nil
}

// UpdateTaskPluginChannelLocked runs update on a task plugin channel while
// every other task plugin channel is locked too, so a check across channels,
// such as one account per plugin, cannot interleave with another login's
// write. update may change Key, Status, OtherInfo and ChannelInfo; as in
// UpdateChannelLocked it may run more than once and must not wait on the
// network or use DB.
func UpdateTaskPluginChannelLocked(channelID int, update func(channel *Channel, others []*Channel) error) error {
	if common.UsingMainDatabase(common.DatabaseTypeSQLite) {
		sqlitePluginLoginLock.Lock()
		defer sqlitePluginLoginLock.Unlock()
	}
	defer lockKeyStatuses(channelID)()
	defer lockChannelProcess(channelID)()
	task, err := newChannelsTask("")
	if err != nil {
		return err
	}
	var saved savedChannel
	err = runSave(context.Background(), func(tx *gorm.DB) error {
		saved = savedChannel{}
		var channels []*Channel
		if err := lockForUpdate(tx).Where("type = ?", constant.ChannelTypeTaskPlugin).Order("id").Find(&channels).Error; err != nil {
			return err
		}
		others := make([]*Channel, 0, len(channels))
		for _, channel := range channels {
			if channel.Id == channelID {
				saved.before, saved.after = channel, channel.editableCopy()
				continue
			}
			others = append(others, channel)
		}
		if saved.after == nil {
			return gorm.ErrRecordNotFound
		}
		if err := update(saved.after, others); err != nil {
			return err
		}
		saved.after.Keys = nil
		var err error
		if saved.written, err = storeChannel(tx, saved.before, saved.after, false); err != nil || !saved.written {
			return err
		}
		saved.told = true
		return addChannelsTask(tx, task, []int{channelID})
	}, channelsTaskStored(task.TaskID))
	if err != nil {
		return err
	}
	saved.publish()
	return nil
}

// CacheUpdateChannelKey publishes a new key for a cached channel. The cached
// channel is replaced by a copy, so a request holding the previous one keeps
// reading a consistent key.
func CacheUpdateChannelKey(id int, key string) {
	if !common.MemoryCacheEnabled {
		return
	}
	changeCachedChannels([]int{id}, func(channel *Channel) {
		channel.Key, channel.Keys = key, nil
		if channel.ChannelInfo.IsMultiKey {
			channel.Keys = channel.GetKeys()
		}
	})
}

// channelRelayConfig returns the relay routes of a task plugin channel's
// plugin that are on for the channel, nil for any other channel. It reads the
// settings without GetSetting or GetOtherSettings, which clear a stored
// setting when it is invalid, so a pricing read never writes the channel.
func channelRelayConfig(ch *Channel) *dto.AdvancedCustomConfig {
	var setting dto.ChannelSettings
	if ch.Type != constant.ChannelTypeTaskPlugin || ch.Setting == nil || common.UnmarshalJsonStr(*ch.Setting, &setting) != nil {
		return nil
	}
	plugin, ok := jsplugin.DefaultRegistry.Get(setting.TaskPluginKey)
	if !ok {
		return nil
	}
	var otherSettings dto.ChannelOtherSettings
	if ch.OtherSettings != "" {
		_ = common.UnmarshalJsonStr(ch.OtherSettings, &otherSettings)
	}
	return plugin.Meta.ChannelRelayConfig(nil, otherSettings.PluginRoutes)
}

// UpdateScheduledChannelLocked persists a completed scheduled result. update
// only compares the prepared key and applies validated data to the current row;
// it must not run JavaScript or perform network I/O, and may run more than
// once. The row lock therefore covers only the short persistence step.
func UpdateScheduledChannelLocked(ctx context.Context, channelID int, update func(channel *Channel) error) (*Channel, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Failed SQL must not include a credential, including in debug mode.
	saved, err := channelSave{id: channelID, quiet: true, change: func(stored *Channel) (bool, error) {
		return true, update(stored)
	}}.run(ctx)
	if err != nil {
		return nil, err
	}
	saved.publish()
	return saved.after, nil
}

// SetScheduledChannelKeyStatus applies an automatic status transition to the
// stored key. Call it only inside UpdateScheduledChannelLocked, after locating
// the key again; a manual disable can never be undone by a plugin.
func SetScheduledChannelKeyStatus(channel *Channel, keyIndex, status int, reason string) bool {
	if channel.Status != common.ChannelStatusEnabled && channel.Status != common.ChannelStatusAutoDisabled {
		return false
	}
	channel.Keys = nil
	keys := []string{channel.Key}
	if channel.ChannelInfo.IsMultiKey {
		keys = channel.GetKeys()
	}
	if keyIndex < 0 || keyIndex >= len(keys) {
		return false
	}
	current := channel.Status
	if channel.ChannelInfo.IsMultiKey {
		current = common.ChannelStatusEnabled
		if stored, ok := channel.ChannelInfo.MultiKeyStatusList[keyIndex]; ok {
			current = stored
		}
	} else if keyIndex != 0 {
		return false
	}
	switch status {
	case common.ChannelStatusEnabled:
		if current != common.ChannelStatusAutoDisabled {
			return false
		}
	case common.ChannelStatusAutoDisabled:
		if current != common.ChannelStatusEnabled || !channel.GetAutoBan() {
			return false
		}
	default:
		return false
	}
	if channel.ChannelInfo.IsMultiKey {
		applyMultiKeyStatusAtIndex(channel, keys, keyIndex, status, reason)
		if status == common.ChannelStatusEnabled {
			delete(channel.ChannelInfo.MultiKeyDisabledReason, keyIndex)
			delete(channel.ChannelInfo.MultiKeyDisabledTime, keyIndex)
		}
	} else {
		channel.Status = status
		info := channel.GetOtherInfo()
		info["status_reason"] = reason
		info["status_time"] = common.GetTimestamp()
		channel.SetOtherInfo(info)
	}
	return true
}
