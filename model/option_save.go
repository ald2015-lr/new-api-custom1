package model

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/QuantumNous/new-api/common"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// How the rows of the options table are written, and how what is written comes
// into force on this node and reaches the others.

// storeOptions writes the options that differ from the stored ones, all of them
// or none, in key order, together with the sync task that makes the other nodes
// load them. Nothing is written when nothing differs.
func storeOptions(values map[string]string) error {
	if len(values) == 1 {
		for key, value := range values {
			return storeOption(key, value)
		}
	}
	task, err := newSyncTask(SyncTopicOptions)
	if err != nil {
		return err
	}
	keys := slices.Sorted(maps.Keys(values))
	var taskID int64
	if err := runSave(context.Background(), func(tx *gorm.DB) error {
		taskID = 0
		var rows []Option
		if err := lockForUpdate(tx).Where(map[string]any{"key": keys}).Order(clause.OrderByColumn{Column: clause.Column{Name: "key"}}).Find(&rows).Error; err != nil {
			return err
		}
		changed := maps.Clone(values)
		for _, row := range rows {
			value, wanted := values[row.Key]
			if !wanted {
				return optionKeyTakenError(keys, row.Key)
			}
			if value == row.Value {
				delete(changed, row.Key)
			}
		}
		if len(changed) == 0 {
			return nil
		}
		options := make([]Option, 0, len(changed))
		for _, key := range slices.Sorted(maps.Keys(changed)) {
			options = append(options, Option{Key: key, Value: changed[key]})
		}
		if err := writeOptionRows(tx, options, false); err != nil {
			return err
		}
		taskID, err = addOptionSyncTask(tx, task)
		return err
	}, optionSaveStored(task)); err != nil {
		return err
	}
	expectNewestSyncTask(SyncTopicOptions, taskID)
	return nil
}

// storeOption writes one option in single statements, which need no
// transaction: the write can be repeated, and the periodic reload of the other
// nodes makes up for a sync task that could not be added. When the answer to a
// write got lost, it looks what is stored before it tells that anything failed.
func storeOption(key, value string) error {
	stored := func(db *gorm.DB) (bool, error) {
		var rows []Option
		if err := db.Where(&Option{Key: key}).Limit(1).Find(&rows).Error; err != nil || len(rows) == 0 {
			return false, err
		}
		if rows[0].Key != key {
			return false, optionKeyTakenError([]string{key}, rows[0].Key)
		}
		return rows[0].Value == value, nil
	}
	written, unanswered := false, false
	for attempt := 1; ; attempt++ {
		found, err := stored(DB)
		if err == nil && !found {
			written = true
			err = writeOptionRows(autocommit(DB), []Option{{Key: key, Value: value}}, false)
			unanswered = unanswered || connectionDropped(err)
		}
		if err == nil {
			break
		}
		again := connectionDropped(err) || repeatAfterServerError(err)
		if again && attempt < saveAttempts {
			saveRetryPause(attempt)
			continue
		}
		if unanswered {
			if found, _ := lookForSave(stored); found {
				break
			}
			return saveUncertain(err)
		}
		if again {
			return nothingSaved(err)
		}
		return err
	}
	common.OptionMapRWMutex.RLock()
	known := common.OptionMap[key] == value
	common.OptionMapRWMutex.RUnlock()
	// A value that is stored but not known here may come from a save that was
	// cut off before its sync task, so the other nodes may not know it either.
	if written || !known {
		BumpSyncTopic(SyncTopicOptions)
	}
	return nil
}

// nothingSaved is the answer to a save that the database did not carry out.
func nothingSaved(err error) error {
	return fmt.Errorf("%w (%w)", common.NewMessage("The database was busy or did not answer. Nothing was saved, please try again"), err)
}

// runLongSave is runSave for a save that takes the longer the more channels
// there are: it has no time limit. One that needs more than saveAttemptLimit
// would be cut off in every attempt and never be stored. After a COMMIT without
// an answer it is looked up but not run again.
func runLongSave(ctx context.Context, save func(tx *gorm.DB) error, stored func(db *gorm.DB) (bool, error)) error {
	for attempt := 1; ; attempt++ {
		committing := false
		err := unprepared(ctx).Transaction(func(tx *gorm.DB) error {
			if err := save(tx); err != nil {
				return err
			}
			committing = true
			return nil
		})
		dropped := connectionDropped(err)
		if err == nil || !dropped && !repeatAfterServerError(err) {
			return err
		}
		if committing && dropped {
			if found, _ := lookForSave(stored); found {
				return nil
			}
			return saveUncertain(err)
		}
		if attempt == saveAttempts {
			return nothingSaved(err)
		}
		common.SysLog(common.LogText("a save is tried again after a database error (attempt %d of %d): %v", attempt, saveAttempts, sanitizeDBError(err)))
		saveRetryPause(attempt)
	}
}

// optionKeyTakenError refuses a key that has no row of its own while the
// database finds stored for it. MySQL compares the options key column case- and
// accent-insensitively, so 'payaddress' finds PayAddress. Writing there would
// change a different setting past the key checks of the settings API, or file a
// secret under a name with other access rules.
func optionKeyTakenError(keys []string, stored string) error {
	key := keys[0]
	for _, candidate := range keys {
		if strings.EqualFold(candidate, stored) {
			key = candidate
		}
	}
	return common.NewMessage("Setting {{key}} cannot be saved: the options table already has the row {{stored}}, which the database treats as the same key", map[string]any{"key": key, "stored": stored})
}

// writeOptionRows writes the rows in one statement. A table that has lost its
// primary key holds rows twice; there every row of a key is updated.
func writeOptionRows(db *gorm.DB, rows []Option, duplicated bool) error {
	if len(rows) == 0 {
		return nil
	}
	if duplicated {
		for _, row := range rows {
			if err := db.Model(&Option{}).Where(&Option{Key: row.Key}).Update("value", row.Value).Error; err != nil {
				return err
			}
		}
		return nil
	}
	return db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "key"}},
		DoUpdates: clause.AssignmentColumns([]string{"value"}),
	}).Create(&rows).Error
}

// addOptionSyncTask adds the sync task of a save as its last statement. It
// takes no lock for the order of the tasks (see addSyncTaskInOrder), which
// saves without a transaction do not wait for: expectNewestSyncTask makes up
// for a task that was overtaken.
func addOptionSyncTask(tx *gorm.DB, task *SystemTask) (int64, error) {
	// A copy: a repeated transaction must not reuse the id of the first one.
	row := *task
	err := tx.Create(&row).Error
	return row.ID, err
}

// optionSaveStored looks for the sync task of a save, which only its
// transaction writes.
func optionSaveStored(task *SystemTask) func(db *gorm.DB) (bool, error) {
	return func(db *gorm.DB) (bool, error) {
		var count int64
		err := db.Model(&SystemTask{}).Where("task_id = ?", task.TaskID).Count(&count).Error
		return count > 0, err
	}
}

// syncTasksInOrder holds, by topic, the oldest sync task this node wrote inside
// a transaction and has not compared with the newest one since.
var syncTasksInOrder = struct {
	sync.Mutex
	oldest map[string]int64
}{oldest: make(map[string]int64)}

// expectNewestSyncTask remembers a task whose transaction has committed. Its id
// was given before the commit, so a node may have loaded the topic for a newer
// task already, without this save.
func expectNewestSyncTask(topic string, taskID int64) {
	if taskID == 0 {
		return
	}
	syncTasksInOrder.Lock()
	defer syncTasksInOrder.Unlock()
	if oldest, waiting := syncTasksInOrder.oldest[topic]; !waiting || taskID < oldest {
		syncTasksInOrder.oldest[topic] = taskID
	}
}

// RepeatOvertakenSyncTasks adds a sync task for every topic where a task of a
// save of this node was not the newest any more when the save was committed, so
// that nodes which loaded the topic before the commit load it again. newest
// holds the newest task ids by task type, read after that commit. It costs a
// reload too many when the newer save simply came later.
func RepeatOvertakenSyncTasks(newest map[string]int64) {
	syncTasksInOrder.Lock()
	var overtaken []string
	for topic, taskID := range syncTasksInOrder.oldest {
		id := newest[SyncTaskType(topic)]
		if id < taskID {
			// newest was read before the commit.
			continue
		}
		delete(syncTasksInOrder.oldest, topic)
		if id > taskID {
			overtaken = append(overtaken, topic)
		}
	}
	syncTasksInOrder.Unlock()
	for _, topic := range overtaken {
		BumpSyncTopic(topic)
	}
}

// optionsInForce counts the options that saves of this node have put in force,
// and holds the count at the last one of each key. A reload that read the table
// before must not bring back the value from before the save.
var optionsInForce = struct {
	sync.Mutex
	count int64
	byKey map[string]int64
}{byKey: make(map[string]int64)}

// publishOption puts a saved option in force on this node.
func publishOption(key, value string) error {
	optionsInForce.Lock()
	defer optionsInForce.Unlock()
	optionsInForce.count++
	optionsInForce.byKey[key] = optionsInForce.count
	return updateOptionMap(key, value)
}

func countOptionsInForce() int64 {
	optionsInForce.Lock()
	defer optionsInForce.Unlock()
	return optionsInForce.count
}

// loadOption puts an option in force that was read from the database when
// countOptionsInForce returned since.
func loadOption(option *Option, since int64) error {
	optionsInForce.Lock()
	defer optionsInForce.Unlock()
	if optionsInForce.byKey[option.Key] > since {
		return nil
	}
	return updateOptionMap(option.Key, option.Value)
}
