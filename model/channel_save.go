package model

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"gorm.io/gorm/schema"
)

// Every write of channels goes through this file: the channel rows, their
// abilities and the sync task that tells the other nodes are one transaction
// (runSave), which takes its locks in one order: channel rows by id, their
// abilities, the topic's lock. This node's memory changes once the database
// has the change (publishChannels, changeCachedChannels), and the whole cache
// is read again in the background.

const (
	// ChannelGroupMaxLength is the length of channels.group, in characters.
	ChannelGroupMaxLength = 1024
	// AbilityGroupMaxLength and AbilityModelMaxLength are the lengths of
	// abilities.group and abilities.model, in characters.
	AbilityGroupMaxLength = 64
	AbilityModelMaxLength = 255

	// channelsPerSave is how many channels a batch changes in one transaction.
	channelsPerSave = 100
	// channelRowsPerInsert keeps one INSERT of channels, whose keys can be
	// long, below max_allowed_packet.
	channelRowsPerInsert = 50
	// maxSyncTaskChannels bounds the ids in a sync task's payload, a TEXT
	// column of 64 KiB on MySQL.
	maxSyncTaskChannels = 5000
	maxSaveIDLength     = 128
)

// ValidateRouting checks the group list and the model list against the columns
// that store them. The database would reject what is too long, or cut it off.
func (channel *Channel) ValidateRouting() error {
	return validateChannelRouting(channel.Group, channel.Models)
}

func validateChannelRouting(groups, models string) error {
	if length := utf8.RuneCountInString(groups); length > ChannelGroupMaxLength {
		return common.NewMessage("The group list is too long: {{length}} characters, at most {{max}}", map[string]any{"length": length, "max": ChannelGroupMaxLength})
	}
	for group := range strings.SplitSeq(groups, ",") {
		if utf8.RuneCountInString(group) > AbilityGroupMaxLength {
			return common.NewMessage("Group name is too long, at most {{max}} characters: {{group}}", map[string]any{"group": group, "max": AbilityGroupMaxLength})
		}
	}
	for model := range strings.SplitSeq(models, ",") {
		if utf8.RuneCountInString(model) > AbilityModelMaxLength {
			return common.NewMessage("Model name is too long: {{model}}", map[string]any{"model": model})
		}
	}
	return nil
}

// channelSchema gives the columns of a channel; table names do not matter here.
var channelSchema = sync.OnceValue(func() *schema.Schema {
	parsed, err := schema.Parse(&Channel{}, &sync.Map{}, schema.NamingStrategy{})
	if err != nil {
		panic(err)
	}
	return parsed
})

// changedColumns are the columns in which after differs from before.
func (before *Channel) changedColumns(after *Channel) map[string]any {
	columns := map[string]any{}
	was, is := reflect.ValueOf(before).Elem(), reflect.ValueOf(after).Elem()
	for _, name := range channelSchema().DBNames {
		field := channelSchema().FieldsByDBName[name]
		value, _ := field.ValueOf(context.Background(), is)
		if previous, _ := field.ValueOf(context.Background(), was); !reflect.DeepEqual(previous, value) {
			columns[name] = value
		}
	}
	return columns
}

// applyEdit sets the fields that edit has: a zero field keeps the stored
// value, as in GORM's Updates. The id and the key are never taken from an edit.
func (channel *Channel) applyEdit(edit *Channel) {
	to, from := reflect.ValueOf(channel).Elem(), reflect.ValueOf(edit).Elem()
	for _, name := range channelSchema().DBNames {
		if name == "id" || name == "key" {
			continue
		}
		field := channelSchema().FieldsByDBName[name]
		if _, zero := field.ValueOf(context.Background(), from); !zero {
			field.ReflectValueOf(context.Background(), to).Set(field.ReflectValueOf(context.Background(), from))
		}
	}
}

// editableCopy is a copy whose key statuses can be changed without changing
// those of channel, which requests may be reading.
func (channel *Channel) editableCopy() *Channel {
	copied := *channel
	copied.ChannelInfo.MultiKeyStatusList = maps.Clone(channel.ChannelInfo.MultiKeyStatusList)
	copied.ChannelInfo.MultiKeyDisabledReason = maps.Clone(channel.ChannelInfo.MultiKeyDisabledReason)
	copied.ChannelInfo.MultiKeyDisabledTime = maps.Clone(channel.ChannelInfo.MultiKeyDisabledTime)
	return &copied
}

// newChannelsTask is the sync task of one save. Its unique id also proves
// afterwards that the save is stored: a saveID, the console's name for the
// request, always gives the same one.
func newChannelsTask(saveID string) (*SystemTask, error) {
	task, err := newSyncTask(SyncTopicChannels)
	if err == nil && saveID != "" {
		task.TaskID = channelSaveTaskID(saveID)
	}
	return task, err
}

func channelSaveTaskID(saveID string) string {
	return fmt.Sprintf("save_%x", sha256.Sum256([]byte(saveID)))[:53]
}

// NormalizeSaveID returns a request's save id, empty when it is unusable.
func NormalizeSaveID(saveID string) string {
	saveID = strings.TrimSpace(saveID)
	if len(saveID) > maxSaveIDLength {
		return ""
	}
	return saveID
}

func addChannelsTask(tx *gorm.DB, task *SystemTask, ids []int) error {
	row := *task // a repeated attempt inserts a row of its own
	payload, err := marshalSystemTaskJSON(SyncTaskPayload{Node: common.NodeName, Channels: ids[:min(len(ids), maxSyncTaskChannels)]})
	if err != nil {
		return err
	}
	row.Payload = payload
	return addSyncTaskInOrder(tx, SyncTopicChannels, &row)
}

func channelsTaskStored(taskID string) func(db *gorm.DB) (bool, error) {
	return func(db *gorm.DB) (bool, error) {
		var count int64
		err := db.Model(&SystemTask{}).Where("task_id = ?", taskID).Count(&count).Error
		return count > 0, err
	}
}

// FindChannelSave tells whether the save a console request named saveID is
// stored, and the channels it changed.
func FindChannelSave(saveID string) (found bool, channelIDs []int, err error) {
	if saveID == "" {
		return false, nil, nil
	}
	task, err := GetSystemTaskByTaskID(channelSaveTaskID(saveID))
	if err != nil || task == nil {
		return false, nil, err
	}
	var payload SyncTaskPayload
	if err := task.DecodePayload(&payload); err != nil {
		return false, nil, err
	}
	return true, payload.Channels, nil
}

// channelSave changes one stored channel.
type channelSave struct {
	id int
	// change edits the stored channel, whose row is locked. It returns whether
	// the other nodes must learn of the change at once. It may run more than
	// once and must not wait on the network or use DB.
	change func(stored *Channel) (tell bool, err error)
	// abilities compares all abilities even when no field they depend on
	// changes, which repairs what an older version left half saved.
	abilities bool
	saveID    string
	// quiet keeps the statements, which can hold a credential, out of the log.
	quiet bool
}

type savedChannel struct {
	before, after *Channel
	written, told bool
}

// lockKeyStatuses keeps the key choice of a multi-key channel out while its
// channel_info is changed: without the memory cache each choice stores the
// polling cursor in the same column. With the memory cache nobody but a save
// writes it, and requests need not wait for the database.
func lockKeyStatuses(channelID int) (unlock func()) {
	if common.MemoryCacheEnabled {
		return func() {}
	}
	lock := GetChannelPollingLock(channelID)
	lock.Lock()
	return lock.Unlock
}

// lockChannelProcess is the row lock of SQLite, which has none and serves one
// node.
func lockChannelProcess(channelID int) (unlock func()) {
	if !common.UsingMainDatabase(common.DatabaseTypeSQLite) {
		return func() {}
	}
	lock := sqliteChannelKeyLock(channelID)
	lock.Lock()
	return lock.Unlock
}

// run stores the change with the abilities and the sync task that follow from
// it. The caller publishes the result to the memory cache.
func (save channelSave) run(ctx context.Context) (savedChannel, error) {
	var saved savedChannel
	task, err := newChannelsTask(save.saveID)
	if err != nil {
		return saved, err
	}
	defer lockKeyStatuses(save.id)()
	defer lockChannelProcess(save.id)()
	err = runSave(ctx, func(tx *gorm.DB) error {
		if save.quiet {
			tx = tx.Session(&gorm.Session{NewDB: true, Logger: logger.Discard})
		}
		saved = savedChannel{before: &Channel{}}
		if err := lockForUpdate(tx).First(saved.before, "id = ?", save.id).Error; err != nil {
			return err
		}
		saved.after = saved.before.editableCopy()
		tell, err := save.change(saved.after)
		if err != nil {
			return err
		}
		saved.after.Keys = nil
		if saved.written, err = storeChannel(tx, saved.before, saved.after, save.abilities); err != nil {
			return err
		}
		if saved.told = save.saveID != "" || saved.written && tell; !saved.told {
			return nil
		}
		return addChannelsTask(tx, task, []int{save.id})
	}, channelsTaskStored(task.TaskID))
	if err != nil && save.saveID != "" {
		// The same request came twice, and the other one stored it.
		if found, _, findErr := FindChannelSave(save.saveID); findErr == nil && found {
			var stored Channel
			if readErr := DB.First(&stored, "id = ?", save.id).Error; readErr == nil {
				saved.after, saved.written, saved.told, err = &stored, true, true, nil
			}
		}
	}
	if err != nil {
		return saved, err
	}
	noteGeminiFreeKeyChannel(saved.after)
	return saved, nil
}

// storeChannel writes what differs between before and after on tx, which holds
// the row locked.
func storeChannel(tx *gorm.DB, before, after *Channel, compareAbilities bool) (written bool, err error) {
	columns := before.changedColumns(after)
	if len(columns) > 0 {
		if err := tx.Model(&Channel{}).Where("id = ?", after.Id).Updates(columns).Error; err != nil {
			return false, err
		}
	}
	changed := func(names ...string) bool {
		return slices.ContainsFunc(names, func(name string) bool { _, ok := columns[name]; return ok })
	}
	switch {
	case compareAbilities || changed("models", "group"):
		if err := after.ValidateRouting(); err != nil {
			return false, err
		}
		synced, err := syncAbilities(tx, []*Channel{after})
		if err != nil {
			return false, err
		}
		return synced || len(columns) > 0, nil
	case changed("status", "priority", "weight", "tag"):
		template := after.abilityFor(abilityPair{})
		shared, _ := template.columns()
		if err := tx.Model(&Ability{}).Where("channel_id = ?", after.Id).Updates(shared.updates()).Error; err != nil {
			return false, err
		}
	}
	return len(columns) > 0, nil
}

// publish puts the saved channel into the memory cache and, when the other
// nodes reload too, reads the whole cache again in the background.
func (saved savedChannel) publish() {
	publishChannels([]*Channel{saved.after}, nil)
	if saved.told {
		ReloadChannelCacheInBackground()
	}
}

// SaveChannelEdit stores an administrator's edit of a channel: the fields edit
// has replace the stored ones, all but the key. prepare, which may be nil,
// then finishes the edited channel; it sees the stored one under the row lock,
// may set its key, and may run more than once. edit becomes the channel as
// stored; before is the channel the edit replaced.
func SaveChannelEdit(edit *Channel, saveID string, prepare func(before, edited *Channel) error) (before *Channel, err error) {
	submitted := *edit
	saved, err := channelSave{id: edit.Id, abilities: true, saveID: saveID, change: func(stored *Channel) (bool, error) {
		before := *stored
		stored.applyEdit(&submitted)
		if prepare != nil {
			if err := prepare(&before, stored); err != nil {
				return false, err
			}
		}
		if stored.ChannelInfo.IsMultiKey {
			// The size follows the stored key list; statuses past it are dropped.
			stored.Keys = nil
			stored.ChannelInfo.MultiKeySize = len(stored.GetKeys())
			statuses := maps.Clone(stored.ChannelInfo.MultiKeyStatusList)
			maps.DeleteFunc(statuses, func(index, _ int) bool { return index >= stored.ChannelInfo.MultiKeySize })
			stored.ChannelInfo.MultiKeyStatusList = statuses
		}
		return true, nil
	}}.run(context.Background())
	if err != nil {
		return nil, err
	}
	*edit = *saved.after
	saved.publish()
	return saved.before, nil
}

// AddChannels stores new channels with their abilities, all or none, and fills
// in their ids. A saveID stores them once however often the request comes: the
// second time it changes nothing and returns the ids the first one stored.
func AddChannels(channels []Channel, saveID string) (earlier []int, err error) {
	if len(channels) == 0 {
		return nil, nil
	}
	for i := range channels {
		if err := channels[i].ValidateRouting(); err != nil {
			return nil, err
		}
	}
	task, err := newChannelsTask(saveID)
	if err != nil {
		return nil, err
	}
	submitted := slices.Clone(channels)
	attempts := 0
	ids := make([]int, len(channels))
	err = runSave(context.Background(), func(tx *gorm.DB) error {
		attempts++
		copy(channels, submitted)
		for chunk := range slices.Chunk(channels, channelRowsPerInsert) {
			// The chunk is backed by channels, so generated ids reach the caller.
			if err := tx.Create(&chunk).Error; err != nil {
				return err
			}
		}
		for i := range channels {
			ids[i] = channels[i].Id
		}
		if err := addAbilitiesOf(tx, channels); err != nil {
			return err
		}
		return addChannelsTask(tx, task, ids)
	}, channelsTaskStored(task.TaskID))
	if err != nil {
		copy(channels, submitted)
		if found, stored, findErr := FindChannelSave(saveID); findErr == nil && found {
			return stored, nil
		}
		return nil, err
	}
	if attempts > 1 {
		// An attempt whose COMMIT got no answer can be the stored one, not the
		// last: the task names the ids that exist.
		var stored SystemTask
		var payload SyncTaskPayload
		if DB.Where("task_id = ?", task.TaskID).First(&stored).Error == nil && stored.DecodePayload(&payload) == nil {
			for i, id := range payload.Channels {
				channels[i].Id = id
			}
		}
	}
	added := make([]*Channel, len(channels))
	for i := range channels {
		noteGeminiFreeKeyChannel(&channels[i])
		added[i] = channels[i].editableCopy()
	}
	publishChannels(added, nil)
	ReloadChannelCacheInBackground()
	return nil, nil
}

// BatchDeleteChannels deletes channels and their abilities, all or none, and
// returns how many channels there were.
func BatchDeleteChannels(ids []int) (int64, error) {
	ids = slices.Clone(ids)
	slices.Sort(ids)
	deleted, err := deleteChannels(func(*gorm.DB) ([]int, error) { return ids, nil })
	return int64(len(deleted)), err
}

// deleteChannels deletes the channels choose returns on the transaction, in
// order of their ids.
func deleteChannels(choose func(tx *gorm.DB) ([]int, error)) (deleted []int, err error) {
	task, err := newChannelsTask("")
	if err != nil {
		return nil, err
	}
	err = runSave(context.Background(), func(tx *gorm.DB) error {
		deleted = nil
		ids, err := choose(tx)
		if err != nil {
			return err
		}
		for chunk := range slices.Chunk(ids, 200) {
			var found []int
			if err := lockForUpdate(tx).Model(&Channel{}).Where("id IN ?", chunk).Order("id").Pluck("id", &found).Error; err != nil {
				return err
			}
			deleted = append(deleted, found...)
		}
		for chunk := range slices.Chunk(ids, 200) {
			if err := tx.Where("id IN ?", chunk).Delete(&Channel{}).Error; err != nil {
				return err
			}
			// Abilities without a channel, left by older versions, go too.
			if err := tx.Where("channel_id IN ?", chunk).Delete(&Ability{}).Error; err != nil {
				return err
			}
		}
		if len(ids) == 0 {
			return nil
		}
		return addChannelsTask(tx, task, deleted)
	}, channelsTaskStored(task.TaskID))
	if err != nil {
		return nil, err
	}
	publishChannels(nil, deleted)
	if len(deleted) > 0 {
		ReloadChannelCacheInBackground()
	}
	return deleted, nil
}

// ChannelSaveFailure is a channel a batch did not change, and why.
type ChannelSaveFailure struct {
	ID  int
	Err error
}

// maxNamedChannelFailures bounds the channels an error message names.
const maxNamedChannelFailures = 20

// channelBatchError names the channels a batch did not change. The others are
// stored.
func channelBatchError(total int, failures []ChannelSaveFailure) error {
	if len(failures) == 0 {
		return nil
	}
	var reasons []string
	named := map[string][]string{}
	for _, failure := range failures[:min(len(failures), maxNamedChannelFailures)] {
		reason := failure.Err.Error()
		if len(named[reason]) == 0 {
			reasons = append(reasons, reason)
		}
		named[reason] = append(named[reason], fmt.Sprintf("#%d", failure.ID))
	}
	parts := make([]string, len(reasons))
	for i, reason := range reasons {
		parts[i] = strings.Join(named[reason], ", ") + ": " + reason
	}
	errors := strings.Join(parts, "; ")
	if len(failures) > maxNamedChannelFailures {
		errors += " …"
	}
	return common.NewMessage("{{failed}} of {{total}} channels were not saved, the others were. {{errors}}", map[string]any{
		"failed": len(failures), "total": total, "errors": errors,
	})
}

// saveChannelBatches runs change on up to channelsPerSave channels per
// transaction. change returns the ids whose rows it changed; with any, the
// other nodes are told in the same transaction. When a transaction fails for
// something its data did, its channels are done one by one, so only the ones
// at fault fail; when the database is unreachable the rest is not tried.
func saveChannelBatches(ids []int, change func(tx *gorm.DB, ids []int) (changed []int, err error)) (saved []int, failures []ChannelSaveFailure) {
	ids = slices.Clone(ids)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	save := func(ids []int) error {
		task, err := newChannelsTask("")
		if err != nil {
			return err
		}
		var changed []int
		err = runSave(context.Background(), func(tx *gorm.DB) error {
			var err error
			if changed, err = change(tx, ids); err != nil || len(changed) == 0 {
				return err
			}
			return addChannelsTask(tx, task, changed)
		}, channelsTaskStored(task.TaskID))
		if err == nil {
			saved = append(saved, changed...)
		}
		return err
	}
	fail := func(ids []int, err error) {
		for _, id := range ids {
			failures = append(failures, ChannelSaveFailure{ID: id, Err: err})
		}
	}
	for start := 0; start < len(ids); start += channelsPerSave {
		chunk := ids[start:min(start+channelsPerSave, len(ids))]
		err := save(chunk)
		if err == nil {
			continue
		}
		if connectionDropped(err) || repeatAfterServerError(err) {
			fail(ids[start:], err)
			break
		}
		if len(chunk) == 1 {
			fail(chunk, err)
			continue
		}
		for _, id := range chunk {
			if err := save([]int{id}); err != nil {
				fail([]int{id}, err)
			}
		}
	}
	return saved, failures
}

// caseByID is an SQL expression that gives each id its own value of column and
// keeps the others.
func caseByID[V any](idColumn, column string, ids []int, value func(id int) V) any {
	var sql strings.Builder
	args := make([]any, 0, 2*len(ids))
	sql.WriteString("CASE " + idColumn)
	for _, id := range ids {
		sql.WriteString(" WHEN ? THEN ?")
		args = append(args, id, value(id))
	}
	sql.WriteString(" ELSE " + column + " END")
	return gorm.Expr(sql.String(), args...)
}

// ChangeChannelStatuses enables or disables channels by hand and returns the
// ids that changed. The error, if any, names the channels that did not.
func ChangeChannelStatuses(ids []int, status int, reason string) ([]int, error) {
	otherInfo := map[int]string{}
	saved, failures := saveChannelBatches(ids, func(tx *gorm.DB, ids []int) ([]int, error) {
		var channels []*Channel
		if err := lockForUpdate(tx).Select("id", "status", "other_info", "channel_info").
			Where("id IN ?", ids).Order("id").Find(&channels).Error; err != nil {
			return nil, err
		}
		var changed []int
		for _, channel := range channels {
			if !channel.changeStatusByHand(status, reason) {
				continue
			}
			changed = append(changed, channel.Id)
			otherInfo[channel.Id] = channel.OtherInfo
		}
		if len(changed) == 0 {
			return nil, nil
		}
		if err := tx.Model(&Channel{}).Where("id IN ?", changed).Updates(map[string]any{
			"status":     status,
			"other_info": caseByID("id", "other_info", changed, func(id int) string { return otherInfo[id] }),
		}).Error; err != nil {
			return nil, err
		}
		return changed, tx.Model(&Ability{}).Where("channel_id IN ?", changed).Update("enabled", status == common.ChannelStatusEnabled).Error
	})
	changeCachedChannels(saved, func(channel *Channel) {
		channel.Status, channel.OtherInfo = status, otherInfo[channel.Id]
	})
	if len(saved) > 0 {
		ReloadChannelCacheInBackground()
	}
	return saved, channelBatchError(len(ids), failures)
}

// channelIDsByTag are the ids of the channels with tag.
func channelIDsByTag(tag string) ([]int, error) {
	var ids []int
	err := DB.Model(&Channel{}).Where("tag = ?", tag).Order("id").Pluck("id", &ids).Error
	return ids, err
}

func EnableChannelByTag(tag string) error {
	ids, err := channelIDsByTag(tag)
	if err == nil {
		_, err = ChangeChannelStatuses(ids, common.ChannelStatusEnabled, "manual tag operation")
	}
	return err
}

// DisableChannelByTag also cancels the automatic restoration of channels that
// were disabled because all their keys were unavailable.
func DisableChannelByTag(tag string) error {
	ids, err := channelIDsByTag(tag)
	if err == nil {
		_, err = ChangeChannelStatuses(ids, common.ChannelStatusManuallyDisabled, "manual tag operation")
	}
	return err
}

// BatchSetChannelTag gives channels tag, or none when it is nil.
func BatchSetChannelTag(ids []int, tag *string) error {
	saved, failures := saveChannelBatches(ids, func(tx *gorm.DB, ids []int) ([]int, error) {
		if err := tx.Model(&Channel{}).Where("id IN ?", ids).Update("tag", tag).Error; err != nil {
			return nil, err
		}
		return ids, tx.Model(&Ability{}).Where("channel_id IN ?", ids).Update("tag", tag).Error
	})
	changeCachedChannels(saved, func(channel *Channel) { channel.Tag = tag })
	if len(saved) > 0 {
		ReloadChannelCacheInBackground()
	}
	return channelBatchError(len(ids), failures)
}

// EditChannelByTag changes the given fields of every channel with tag.
func EditChannelByTag(tag string, newTag *string, modelMapping *string, models *string, group *string, priority *int64, weight *uint, paramOverride *string, headerOverride *string) error {
	columns, shared := map[string]any{}, map[string]any{}
	if newTag != nil && *newTag != tag {
		columns["tag"], shared["tag"] = *newTag, *newTag
	}
	if priority != nil {
		columns["priority"], shared["priority"] = *priority, *priority
	}
	if weight != nil {
		columns["weight"], shared["weight"] = *weight, *weight
	}
	for name, value := range map[string]*string{"model_mapping": modelMapping, "param_override": paramOverride, "header_override": headerOverride} {
		if value != nil {
			columns[name] = *value
		}
	}
	routing := false
	if models != nil && *models != "" {
		columns["models"], routing = *models, true
	}
	if group != nil && *group != "" {
		columns["group"], routing = *group, true
	}
	if len(columns) == 0 {
		return nil
	}
	if routing {
		var groupList, modelList string
		if group != nil {
			groupList = *group
		}
		if models != nil {
			modelList = *models
		}
		if err := validateChannelRouting(groupList, modelList); err != nil {
			return err
		}
	}
	ids, err := channelIDsByTag(tag)
	if err != nil {
		return err
	}
	saved, failures := saveChannelBatches(ids, func(tx *gorm.DB, ids []int) ([]int, error) {
		if err := tx.Model(&Channel{}).Where("id IN ?", ids).Updates(columns).Error; err != nil {
			return nil, err
		}
		if routing {
			channels, err := lockChannelsForAbilities(tx, ids)
			if err == nil {
				_, err = syncAbilities(tx, channels)
			}
			return ids, err
		}
		if len(shared) == 0 {
			return ids, nil
		}
		return ids, tx.Model(&Ability{}).Where("channel_id IN ?", ids).Updates(shared).Error
	})
	changeCachedChannels(saved, func(channel *Channel) {
		if newTag != nil {
			channel.Tag = newTag
		}
		if priority != nil {
			channel.Priority = priority
		}
		if weight != nil {
			channel.Weight = weight
		}
		if modelMapping != nil {
			channel.ModelMapping = modelMapping
		}
		if paramOverride != nil {
			channel.ParamOverride = paramOverride
		}
		if headerOverride != nil {
			channel.HeaderOverride = headerOverride
		}
		if models != nil && *models != "" {
			channel.Models = *models
		}
		if group != nil && *group != "" {
			channel.Group = *group
		}
	})
	if len(saved) > 0 {
		ReloadChannelCacheInBackground()
	}
	return channelBatchError(len(ids), failures)
}

// SetChannelStatus changes the status of a channel, or of one key of a
// multi-key channel when usingKey names it, and reports whether anything
// changed. An error means that nothing was stored.
//
// The database comes first. Only an automatic disable takes the channel or
// the key out of this node's memory before that, so that requests stop using
// what just failed at once and need not wait for the database; when it cannot
// be stored, the next reload brings back what the database holds, and the next
// failure tries again.
func SetChannelStatus(channelID int, usingKey string, status int, reason, saveID string) (changed bool, err error) {
	automatic := status == common.ChannelStatusAutoDisabled
	if automatic && !disableCachedChannel(channelID, usingKey, reason) {
		return false, nil
	}
	saved, err := channelSave{id: channelID, saveID: saveID, change: func(stored *Channel) (bool, error) {
		if !automatic && usingKey == "" {
			// A status set by hand names no key; it reaches every node within
			// seconds.
			stored.changeStatusByHand(status, reason)
			return true, nil
		}
		// An automatic change is left to the periodic channel sync: the keys of
		// busy channels change status often, and each task reloads the whole
		// channel cache on every node. But the master runs a plugin's scheduled
		// hook when a key is disabled automatically.
		tell := automatic && !common.IsMasterNode && channelPluginHasHook(stored, "scheduled")
		// A request failure must not replace an administrator's disable, which
		// the automatic recovery would then undo.
		if automatic && stored.Status == common.ChannelStatusManuallyDisabled || stored.Status == status {
			return tell, nil
		}
		stored.changeStatusAutomatically(usingKey, status, reason)
		return tell, nil
	}}.run(context.Background())
	if automatic {
		if err != nil || !saved.written {
			// Memory and database disagree.
			ReloadChannelCacheInBackground()
			return false, err
		}
		disableCachedChannel(channelID, usingKey, reason) // the key may be new to this node
		return true, nil
	}
	if err != nil {
		return false, err
	}
	// Also when nothing changed: this node may have shown another status.
	saved.told = saved.told && saved.written
	saved.publish()
	return saved.written, nil
}

// UpdateChannelStatus is SetChannelStatus for callers that nobody waits for.
func UpdateChannelStatus(channelId int, usingKey string, status int, reason string) (changed bool) {
	changed, err := SetChannelStatus(channelId, usingKey, status, reason, "")
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		common.SysLog(common.LogText("failed to update channel status: channel_id=%d, status=%d, error=%v", channelId, status, err))
	}
	return changed
}

// changeStatusByHand sets the status an administrator chose, with its reason,
// and reports whether anything changed.
func (channel *Channel) changeStatusByHand(status int, reason string) bool {
	// Disabling by hand must replace the exhaustion reason even when the
	// channel is disabled already: it would be restored automatically.
	overridesKeyExhaustion := channel.ChannelInfo.IsMultiKey && status == common.ChannelStatusManuallyDisabled &&
		reason != ChannelStatusReasonAllKeysDisabled &&
		channel.GetOtherInfo()["status_reason"] == ChannelStatusReasonAllKeysDisabled
	if channel.Status == status && !overridesKeyExhaustion {
		return false
	}
	channel.setStatus(status, reason)
	return true
}

// changeStatusAutomatically sets the status that follows from a request or a
// test of usingKey: that of the key in a multi-key channel, whose own status
// follows its keys, and that of the channel otherwise.
func (channel *Channel) changeStatusAutomatically(usingKey string, status int, reason string) {
	if channel.ChannelInfo.IsMultiKey && usingKey != "" {
		handlerMultiKeyUpdate(channel, usingKey, status, reason)
		return
	}
	channel.setStatus(status, reason)
}

func (channel *Channel) setStatus(status int, reason string) {
	channel.Status = status
	info := channel.GetOtherInfo()
	info["status_reason"] = reason
	info["status_time"] = common.GetTimestamp()
	channel.SetOtherInfo(info)
}

// SaveChannelModels stores what an upstream model check found: change edits
// the stored channel's models and settings.
func SaveChannelModels(channelID int, change func(stored *Channel) error) (*Channel, error) {
	saved, err := channelSave{id: channelID, change: func(stored *Channel) (bool, error) {
		models := stored.Models
		err := change(stored)
		return stored.Models != models, err
	}}.run(context.Background())
	if err != nil {
		return nil, err
	}
	saved.publish()
	return saved.after, nil
}
