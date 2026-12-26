package model

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/glebarez/sqlite"
	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// holdChannelReloads keeps the reloads that saves ask for from running, so a
// test sees what the save itself did to the memory cache.
func holdChannelReloads(t *testing.T) {
	t.Helper()
	InitChannelCache() // none is under way
	channelReloads.Lock()
	channelReloads.running, channelReloads.next = &channelReload{done: make(chan struct{})}, nil
	channelReloads.Unlock()
	t.Cleanup(func() {
		channelReloads.Lock()
		channelReloads.running, channelReloads.next = nil, nil
		channelReloads.Unlock()
	})
}

// cachedChannels is everything the memory cache holds of the channels, in a
// form that compares by content.
func cachedChannels(t *testing.T) map[string]any {
	t.Helper()
	aliases := loadFreshTaskAliasViewForTest()
	channelSyncLock.RLock()
	defer channelSyncLock.RUnlock()
	channels := map[int]string{}
	for id, channel := range channelsIDM {
		encoded, err := common.Marshal(channel)
		require.NoError(t, err)
		channels[id] = strings.NewReplacer(`"multi_key_status_list":{}`, `"multi_key_status_list":null`).Replace(string(encoded)) + fmt.Sprint(channel.Keys)
	}
	configs, err := common.Marshal(channel2advancedCustomConfig)
	require.NoError(t, err)
	routes, err := common.Marshal(group2model2channels)
	require.NoError(t, err)
	enabled := enabledModelsSnapshot.Load()
	return map[string]any{"channels": channels, "routes": string(routes), "configs": string(configs),
		"by group": enabled.byGroup, "all": enabled.all, "aliases": aliases}
}

func loadFreshTaskAliasViewForTest() map[string]TaskAliasTarget {
	return taskAliasViewPtr.Load().byFold
}

// storedChannels is what the database holds of the channels.
func storedChannels(t *testing.T) string {
	t.Helper()
	var channels []Channel
	require.NoError(t, DB.Order("id").Find(&channels).Error)
	var abilities []Ability
	require.NoError(t, DB.Order(commonGroupCol+", model, channel_id").Find(&abilities).Error)
	var tasks int64
	require.NoError(t, DB.Model(&SystemTask{}).Count(&tasks).Error)
	encoded, err := common.Marshal([]any{channels, abilities, tasks})
	require.NoError(t, err)
	return string(encoded)
}

// requireAbilitiesMatchChannels checks every ability against the channel rows.
func requireAbilitiesMatchChannels(t *testing.T, step string) {
	t.Helper()
	var channels []*Channel
	require.NoError(t, DB.Order("id").Find(&channels).Error)
	want := map[string]abilityColumns{}
	key := func(ability *Ability) string {
		return fmt.Sprintf("%d|%s|%s", ability.ChannelId, ability.Group, ability.Model)
	}
	for _, channel := range channels {
		for _, pair := range channel.abilityPairs() {
			ability := channel.abilityFor(pair)
			want[key(&ability)], _ = ability.columns()
		}
	}
	var abilities []Ability
	require.NoError(t, DB.Find(&abilities).Error)
	got := map[string]abilityColumns{}
	for i := range abilities {
		got[key(&abilities[i])], _ = abilities[i].columns()
	}
	require.Equal(t, want, got, step)
}

// Whatever a save changes, this node's memory is afterwards what a reload of
// all channels makes of the database: the routing table with its order, the
// channels with their keys and polling cursor, the lists of enabled models,
// the Advanced Custom configs and the task model aliases. The abilities follow
// the channel rows. The changes are random, from a fixed seed.
func TestSavedChannelsInMemoryMatchAReload(t *testing.T) {
	forEachChannelCacheDatabase(t, func(t *testing.T, dialect string) {
		registerModelTestPlugin(t, dualPluginSource, "save-dual")
		holdChannelReloads(t)
		steps := 400
		if dialect != "sqlite" {
			steps = 150
		}
		random := rand.New(rand.NewPCG(7, 11))
		some := func(values ...string) string {
			random.Shuffle(len(values), func(i, j int) { values[i], values[j] = values[j], values[i] })
			return strings.Join(values[:1+random.IntN(len(values))], ",")
		}
		groups := func() string { return some("default", "vip", " vip", "VIP2", "svip") }
		models := func() string {
			return some("gpt-4o", "gpt-4o", "claude-sonnet-4", "Qwen-Max", "o3", "alias-a", "alias-b", "dual-video", "gpt_oss")
		}
		var ids []int
		anyID := func() int { return ids[random.IntN(len(ids))] }
		newChannel := func() Channel {
			priority, weight := int64(random.IntN(4)), uint(random.IntN(3))
			channel := Channel{Name: "random", Type: constant.ChannelTypeOpenAI, Key: "sk-one", Status: common.ChannelStatusEnabled,
				Models: models(), Group: groups(), Priority: &priority, Weight: &weight}
			switch random.IntN(4) {
			case 0:
				channel.Key = "sk-a\nsk-b\nsk-c"
				channel.ChannelInfo = ChannelInfo{IsMultiKey: true, MultiKeySize: 3, MultiKeyMode: constant.MultiKeyModePolling}
			case 1:
				channel.Type = constant.ChannelTypeAdvancedCustom
				channel.SetOtherSettings(pricingEndpointAdvancedCustomConfig(dto.AdvancedCustomRoute{IncomingPath: "/v1/chat/completions", UpstreamPath: fmt.Sprintf("/v%d", random.IntN(9))}))
			case 2:
				mapping := `{"alias-a":"dual-video","alias-b":"gpt-4o"}`
				channel.ModelMapping = &mapping
			}
			return channel
		}
		add := func() {
			channels := []Channel{newChannel(), newChannel()}
			require.NoError(t, BatchInsertChannels(channels))
			ids = append(ids, channels[0].Id, channels[1].Id)
		}
		for range 5 {
			add()
		}
		reason := "random"
		operations := []struct {
			name string
			run  func()
		}{
			{"add", func() {
				if len(ids) < 14 {
					add()
				}
			}},
			{"delete", func() {
				if len(ids) > 6 {
					id := anyID()
					ids = slices.DeleteFunc(ids, func(other int) bool { return other == id })
					require.NoError(t, (&Channel{Id: id}).Delete())
				}
			}},
			{"edit", func() {
				edit := newChannel()
				edit.Id, edit.ChannelInfo, edit.Status = anyID(), ChannelInfo{}, 0
				_, err := SaveChannelEdit(&edit, "", nil)
				require.NoError(t, err)
			}},
			{"rename", func() {
				require.NoError(t, (&Channel{Id: anyID(), Name: fmt.Sprint("name ", random.IntN(9))}).Update())
			}},
			{"new key", func() {
				_, err := SaveChannelEdit(&Channel{Id: anyID()}, "", func(_, edited *Channel) error {
					edited.Key = "sk-new\nsk-newer"
					return nil
				})
				require.NoError(t, err)
			}},
			{"status by hand", func() {
				_, err := SetChannelStatus(anyID(), "", 1+random.IntN(2), reason, "")
				require.NoError(t, err)
			}},
			{"automatic disable", func() { UpdateChannelStatus(anyID(), some("sk-one", "sk-b"), common.ChannelStatusAutoDisabled, reason) }},
			{"automatic enable", func() { UpdateChannelStatus(anyID(), "sk-one", common.ChannelStatusEnabled, "") }},
			{"batch status", func() {
				_, err := ChangeChannelStatuses([]int{anyID(), anyID(), anyID(), 999999}, 1+random.IntN(2), reason)
				require.NoError(t, err)
			}},
			{"batch tag", func() {
				tag := some("blue", "red")
				_, err := BatchSetChannelTag([]int{anyID(), anyID(), anyID()}, &tag)
				require.NoError(t, err)
			}},
			{"tag edit", func() {
				newTag, mapping, list, groupList := some("blue", "red"), `{"alias-b":"dual-video"}`, models(), groups()
				priority, weight := int64(random.IntN(4)), uint(random.IntN(3))
				_, err := EditChannelByTag("blue", &newTag, &mapping, &list, &groupList, &priority, &weight, nil, nil)
				require.NoError(t, err)
			}},
			{"tag priority", func() {
				priority := int64(random.IntN(4))
				_, err := EditChannelByTag("red", nil, nil, nil, nil, &priority, nil, nil, nil)
				require.NoError(t, err)
			}},
			{"tag off and on", func() {
				_, err := DisableChannelByTag("red")
				require.NoError(t, err)
				_, err = EnableChannelByTag("blue")
				require.NoError(t, err)
			}},
			{"reorder", func() {
				order, err := GetChannelPriorityOrder()
				require.NoError(t, err)
				a, b := anyID(), anyID()
				if a != b {
					_, err = ReorderChannelPriority(ChannelPriorityMove{Revision: order.Revision, ID: a, TargetID: b, Position: some("before", "after", "same")[:4]})
					if !errors.Is(err, ErrChannelPriorityInvalid) {
						require.NoError(t, err)
					}
				}
			}},
			{"polling", func() {
				for _, id := range ids {
					channel, err := CacheGetChannel(id)
					require.NoError(t, err)
					_, _, _ = channel.GetNextEnabledKey()
				}
			}},
			{"upstream models", func() {
				_, err := SaveChannelModels(anyID(), func(stored *Channel) error {
					stored.Models, stored.OtherSettings = models(), strings.Replace(stored.OtherSettings, "/v1/", "/v1/", 1)
					return nil
				})
				require.NoError(t, err)
			}},
		}
		for step := range steps {
			operation := operations[random.IntN(len(operations))]
			operation.run()
			afterSave := cachedChannels(t)
			require.NoError(t, loadChannelCache())
			require.Equal(t, cachedChannels(t), afterSave, "step %d: %s", step, operation.name)
			if step%10 == 0 {
				requireAbilitiesMatchChannels(t, operation.name)
			}
		}
		requireAbilitiesMatchChannels(t, "end")
	})
}

// failStatement makes the nth statement from now on fail with err, times
// times, and returns how many statements there were.
func failStatement(t *testing.T, nth int, times int, err error) (count *atomic.Int32) {
	t.Helper()
	count = &atomic.Int32{}
	fail := func(tx *gorm.DB) {
		if n := int(count.Add(1)); n >= nth && n < nth+times {
			_ = tx.AddError(err)
		}
	}
	callbacks := DB.Callback()
	require.NoError(t, callbacks.Query().Before("gorm:query").Register("test:fail_query", fail))
	require.NoError(t, callbacks.Create().Before("gorm:create").Register("test:fail_create", fail))
	require.NoError(t, callbacks.Update().Before("gorm:update").Register("test:fail_update", fail))
	require.NoError(t, callbacks.Delete().Before("gorm:delete").Register("test:fail_delete", fail))
	return count
}

func stopFailing() {
	callbacks := DB.Callback()
	_ = callbacks.Query().Remove("test:fail_query")
	_ = callbacks.Create().Remove("test:fail_create")
	_ = callbacks.Update().Remove("test:fail_update")
	_ = callbacks.Delete().Remove("test:fail_delete")
}

// channelSaves are the ways to change stored channels, each on the channels
// 81001 (two keys) to 81003, all tagged "blue".
func channelSaves() map[string]func() error {
	newTag, models, groups := "red", "gpt-4o,o3", "vip,svip"
	priority := int64(9)
	return map[string]func() error{
		"edit with models": func() error {
			_, err := SaveChannelEdit(&Channel{Id: 81001, Models: "gpt-4o,o3", Group: "default,svip", Priority: &priority}, "", nil)
			return err
		},
		"priority cell": func() error { return (&Channel{Id: 81001, Priority: &priority}).Update() },
		"status": func() error {
			_, err := SetChannelStatus(81001, "", common.ChannelStatusManuallyDisabled, "test", "")
			return err
		},
		"add": func() error {
			return BatchInsertChannels([]Channel{{Name: "a", Models: "m1,m2", Group: "default"}, {Name: "b", Models: "m1", Group: "vip"}})
		},
		"copy":         func() error { return (&Channel{Name: "copy", Models: "m1,m2", Group: "default"}).Insert() },
		"delete":       func() error { return (&Channel{Id: 81001}).Delete() },
		"delete batch": func() error { _, err := BatchDeleteChannels([]int{81001, 81002}); return err },
		"batch status": func() error { _, err := ChangeChannelStatuses([]int{81001}, 2, "test"); return err },
		"batch tag":    func() error { _, err := BatchSetChannelTag([]int{81001}, &newTag); return err },
		"tag edit": func() error {
			_, err := EditChannelByTag("green", &newTag, nil, &models, &groups, nil, nil, nil, nil)
			return err
		},
		"tag priority": func() error {
			_, err := EditChannelByTag("green", nil, nil, nil, nil, &priority, nil, nil, nil)
			return err
		},
		"disable a key": func() error { return disableFirstKey(81002) },
		"delete a key": func() error {
			_, err := UpdateChannelLocked(81002, func(stored *Channel) error {
				stored.Key, stored.ChannelInfo.MultiKeySize = "sk-b", 1
				return nil
			})
			return err
		},
		"upstream models": func() error {
			_, err := SaveChannelModels(81001, func(stored *Channel) error { stored.Models = "o3"; return nil })
			return err
		},
		"reorder": func() error {
			order, err := GetChannelPriorityOrder()
			if err == nil {
				_, err = ReorderChannelPriority(ChannelPriorityMove{Revision: order.Revision, ID: 81001, TargetID: 81002, Position: "after"})
			}
			return err
		},
	}
}

func disableFirstKey(id int) error {
	_, err := UpdateChannelLocked(id, func(stored *Channel) error {
		stored.ChannelInfo.MultiKeyStatusList = map[int]int{0: common.ChannelStatusManuallyDisabled}
		return nil
	})
	return err
}

func storeTestChannels(t *testing.T) {
	t.Helper()
	for _, table := range []string{"abilities", "channels", "system_tasks"} {
		require.NoError(t, DB.Exec("DELETE FROM "+table).Error)
	}
	blue, green := "blue", "green"
	five, one := int64(5), int64(1)
	require.NoError(t, BatchInsertChannels([]Channel{
		{Id: 81001, Name: "one", Key: "sk-one", Status: common.ChannelStatusEnabled, Models: "gpt-4o,claude-sonnet-4", Group: "default,vip", Priority: &five, Tag: &green},
		{Id: 81002, Name: "two", Key: "sk-a\nsk-b", Status: common.ChannelStatusEnabled, Models: "gpt-4o", Group: "default", Priority: &one, Tag: &blue,
			ChannelInfo: ChannelInfo{IsMultiKey: true, MultiKeySize: 2, MultiKeyMode: constant.MultiKeyModePolling}},
	}))
}

// A save is stored completely or not at all, whichever of its statements
// fails, says so, and leaves the memory cache alone; the same save works
// afterwards. After an error that the same transaction can survive, such as a
// deadlock, it is stored at the second attempt, and after the third it says
// that nothing is saved.
func TestChannelSavesAreAllOrNothing(t *testing.T) {
	pause := saveRetryPause
	saveRetryPause = func(int) {}
	t.Cleanup(func() { saveRetryPause = pause })
	forEachChannelCacheDatabase(t, func(t *testing.T, _ string) {
		holdChannelReloads(t)
		broken := errors.New("broken statement")
		deadlock := &mysql.MySQLError{Number: 1213, Message: "Deadlock found when trying to get lock"}
		// These read the order or the tag's channels first.
		firstReadIsOutside := map[string]bool{"reorder": true, "tag edit": true, "tag priority": true}
		for name := range channelSaves() {
			t.Run(name, func(t *testing.T) {
				t.Cleanup(stopFailing)
				storeTestChannels(t)
				all := failStatement(t, 1000, 1, broken)
				require.NoError(t, channelSaves()[name]())
				stopFailing()
				statements := int(all.Load())
				require.LessOrEqual(t, statements, 9, "statements of one save")
				for nth := 1; nth <= statements; nth++ {
					storeTestChannels(t)
					before, memory := storedChannels(t), cachedChannels(t)
					failStatement(t, nth, 100, broken)
					err := channelSaves()[name]()
					stopFailing()
					require.ErrorContains(t, err, "broken statement", "statement %d", nth)
					require.Equal(t, before, storedChannels(t), "statement %d", nth)
					require.Equal(t, memory, cachedChannels(t), "statement %d", nth)

					failStatement(t, nth, 1, deadlock)
					err = channelSaves()[name]()
					stopFailing()
					if firstReadIsOutside[name] && nth == 1 {
						require.Error(t, err, "a read before the save is not repeated")
						continue
					}
					require.NoError(t, err, "statement %d fails once with a deadlock", nth)
					require.NotEqual(t, before, storedChannels(t))
					requireAbilitiesMatchChannels(t, name)
				}
				storeTestChannels(t)
				before := storedChannels(t)
				failStatement(t, 1, 100, deadlock)
				err := channelSaves()[name]()
				stopFailing()
				require.Error(t, err)
				if !firstReadIsOutside[name] {
					var message *common.Message
					require.ErrorAs(t, err, &message)
				}
				require.Equal(t, before, storedChannels(t))
			})
		}
	})
}

// commitFaults is a SQLite driver whose COMMITs can lose their answer, after
// the database got them or before.
type commitFaults struct {
	driver.Connector
	lose   atomic.Int32 // the next COMMITs without an answer
	stored bool         // whether the database got them
	err    error        // what the driver reports then
}

type faultyConn struct {
	driver.Conn
	faults *commitFaults
}

type faultyTx struct {
	driver.Tx
	faults *commitFaults
}

func (f *commitFaults) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := f.Connector.Connect(ctx)
	return &faultyConn{Conn: conn, faults: f}, err
}

func (c *faultyConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	tx, err := c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
	return &faultyTx{Tx: tx, faults: c.faults}, err
}

func (c *faultyConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}

func (c *faultyConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

func (c *faultyConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	return c.Conn.(driver.ConnPrepareContext).PrepareContext(ctx, query)
}

func (tx *faultyTx) Commit() error {
	if tx.faults.lose.Load() <= 0 {
		return tx.Tx.Commit()
	}
	tx.faults.lose.Add(-1)
	if tx.faults.stored {
		_ = tx.Tx.Commit()
	} else {
		_ = tx.Tx.Rollback()
	}
	return tx.faults.err
}

type dsnConnector struct {
	driver driver.Driver
	dsn    string
}

func (c dsnConnector) Connect(context.Context) (driver.Conn, error) { return c.driver.Open(c.dsn) }
func (c dsnConnector) Driver() driver.Driver                        { return c.driver }

// When the connection drops during COMMIT, the save looks at what is stored:
// it is done when the database got the COMMIT and repeated when it did not,
// so channels are added once either way, with the ids they are stored under.
// When nobody can tell, the answer says so.
func TestChannelSaveSurvivesALostCommit(t *testing.T) {
	pause := saveRetryPause
	saveRetryPause = func(int) {}
	t.Cleanup(func() { saveRetryPause = pause })
	useMemoryChannelCache(t)
	holdChannelReloads(t)

	plain, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	faults := &commitFaults{Connector: dsnConnector{driver: plain.Driver(), dsn: filepath.Join(t.TempDir(), "commit.db")}, err: driver.ErrBadConn}
	require.NoError(t, plain.Close())
	sqlDB := sql.OpenDB(faults)
	db, err := gorm.Open(sqlite.Dialector{Conn: sqlDB}, &gorm.Config{PrepareStmt: true})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&Channel{}, &Ability{}, &SystemTask{}, &SystemTaskLock{}))
	previous := DB
	DB = db
	t.Cleanup(func() {
		DB = previous
		_ = sqlDB.Close()
	})

	for _, stored := range []bool{true, false} {
		for name := range channelSaves() {
			t.Run(fmt.Sprintf("%s, stored=%t", name, stored), func(t *testing.T) {
				storeTestChannels(t)
				require.NoError(t, channelSaves()[name]())
				var channels, tasks int64
				require.NoError(t, DB.Model(&Channel{}).Count(&channels).Error)
				require.NoError(t, DB.Model(&SystemTask{}).Count(&tasks).Error)

				storeTestChannels(t)
				faults.stored = stored
				faults.lose.Store(1)
				require.NoError(t, channelSaves()[name]())
				require.Zero(t, faults.lose.Load())
				requireAbilitiesMatchChannels(t, name)
				var again, tasksAgain int64
				require.NoError(t, DB.Model(&Channel{}).Count(&again).Error)
				require.NoError(t, DB.Model(&SystemTask{}).Count(&tasksAgain).Error)
				assert.Equal(t, channels, again)
				assert.Equal(t, tasks, tasksAgain)
			})
		}
		// Whatever the database, the proxy in front of it or the driver calls
		// it, the channels are added once. Also a statement before the COMMIT
		// can be the one that loses its answer, and nothing is stored then.
		for i, lost := range []error{
			// The number of a proxy, which can mean anything but at a COMMIT.
			&mysql.MySQLError{Number: 2013, Message: "Lost connection to MySQL server during query"},
			driver.ErrBadConn, mysql.ErrInvalidConn,
			&mysql.MySQLError{Number: 1053, Message: "Server shutdown in progress"},
			&mysql.MySQLError{Number: 1927, Message: "Connection was killed"},
			&pgconn.PgError{Code: "57P01", Message: "terminating connection due to administrator command"},
			&pgconn.PgError{Code: "08006", Message: "server closed the connection"},
			fmt.Errorf("the connection was lost before the answer: %w", io.ErrUnexpectedEOF),
		} {
			storeTestChannels(t)
			added := []Channel{{Name: "answer lost", Models: "m1", Group: "default"}}
			faults.stored, faults.err = stored, lost
			faults.lose.Store(1)
			assert.NoError(t, BatchInsertChannels(added), "%v, stored=%t", lost, stored)
			var found []Channel
			require.NoError(t, DB.Where("name = ?", "answer lost").Find(&found).Error)
			if assert.Len(t, found, 1, "%v, stored=%t", lost, stored) {
				assert.Equal(t, found[0].Id, added[0].Id)
			}
			if i == 0 {
				continue
			}
			failStatement(t, 1, 1, lost)
			err := BatchInsertChannels([]Channel{{Name: "statement lost", Models: "m1", Group: "default"}})
			stopFailing()
			assert.NoError(t, err, "%v", lost)
		}
		faults.err = driver.ErrBadConn
	}

	storeTestChannels(t)
	faults.stored = true
	faults.lose.Store(1)
	require.NoError(t, DB.Callback().Query().Before("gorm:query").Register("test:no_look", func(tx *gorm.DB) {
		if tx.Statement.Table == "system_tasks" {
			_ = tx.AddError(driver.ErrBadConn)
		}
	}))
	_, err = SetChannelStatus(81001, "", common.ChannelStatusManuallyDisabled, "test", "")
	require.NoError(t, DB.Callback().Query().Remove("test:no_look"))
	require.ErrorContains(t, err, "not known whether the change was stored")
}

// A request the console names is stored once: the second copy of an add
// returns the channels of the first, and the save can be looked up by its
// name.
func TestNamedChannelSaveIsStoredOnce(t *testing.T) {
	forEachChannelCacheDatabase(t, func(t *testing.T, _ string) {
		requireState := func(name string, want ChannelSaveState, wantIDs []int) {
			t.Helper()
			state, ids, err := FindChannelSave(name)
			require.NoError(t, err)
			assert.Equal(t, want, state)
			assert.Equal(t, wantIDs, ids)
		}
		requireState("request-1", ChannelSaveMissing, nil)

		channels := []Channel{{Name: "once", Models: "m1", Group: "default"}, {Name: "once", Models: "m2", Group: "default"}}
		earlier, err := AddChannels(slices.Clone(channels), "request-1")
		require.NoError(t, err)
		assert.Empty(t, earlier)
		var ids []int
		require.NoError(t, DB.Model(&Channel{}).Where("name = ?", "once").Order("id").Pluck("id", &ids).Error)
		require.Len(t, ids, 2)

		earlier, err = AddChannels(channels, "request-1")
		require.NoError(t, err)
		assert.Equal(t, ids, earlier)
		var count int64
		require.NoError(t, DB.Model(&Channel{}).Where("name = ?", "once").Count(&count).Error)
		assert.EqualValues(t, 2, count)
		requireState("request-1", ChannelSaveStored, ids)

		edit := &Channel{Id: ids[0], Name: "renamed"}
		_, err = SaveChannelEdit(edit, "request-2", nil)
		require.NoError(t, err)
		_, err = SaveChannelEdit(&Channel{Id: ids[0], Name: "renamed"}, "request-2", nil)
		require.NoError(t, err, "the same edit twice")
		requireState("request-2", ChannelSaveStored, ids[:1])
	})
}

// The console says that nothing was saved only after it withdrew the save. A
// save that is stored cannot be withdrawn any more, and one that comes later,
// or is still trying, is not stored, so trying again never does it twice.
func TestWithdrawnChannelSaveIsNeverStored(t *testing.T) {
	pause := saveRetryPause
	t.Cleanup(func() { saveRetryPause = pause })
	deleteFirstKey := func(name string) error {
		_, err := UpdateChannelLockedAs(81002, name, func(stored *Channel) error {
			keys := stored.GetKeys()
			stored.Key, stored.ChannelInfo.MultiKeySize = strings.Join(keys[1:], "\n"), len(keys)-1
			return nil
		})
		return err
	}
	saves := map[string]func(name string) error{
		"delete key": deleteFirstKey,
		"edit": func(name string) error {
			_, err := SaveChannelEdit(&Channel{Id: 81001, Models: "o3"}, name, nil)
			return err
		},
		"status": func(name string) error {
			_, err := SetChannelStatus(81001, "", common.ChannelStatusManuallyDisabled, "test", name)
			return err
		},
		"add": func(name string) error {
			_, err := AddChannels([]Channel{{Name: "added", Models: "m1", Group: "default"}}, name)
			return err
		},
	}
	forEachChannelCacheDatabase(t, func(t *testing.T, _ string) {
		holdChannelReloads(t)
		for kind, save := range saves {
			t.Run(kind, func(t *testing.T) {
				t.Cleanup(stopFailing)
				content := func() (string, map[string]any) {
					var channels []Channel
					require.NoError(t, DB.Order("id").Find(&channels).Error)
					encoded, err := common.Marshal(channels)
					require.NoError(t, err)
					return string(encoded), cachedChannels(t)
				}
				storeTestChannels(t)
				before, memory := content()

				// It has not reached the server when the console gives up.
				state, _, err := WithdrawChannelSave("late")
				require.NoError(t, err)
				require.Equal(t, ChannelSaveWithdrawn, state)
				require.ErrorIs(t, save("late"), ErrChannelSaveWithdrawn)
				// It is between two attempts.
				attempts := 0
				saveRetryPause = func(int) {
					attempts++
					assert.True(t, ChannelSaveRunning("busy"))
					state, _, err := WithdrawChannelSave("busy")
					require.NoError(t, err)
					require.Equal(t, ChannelSaveWithdrawn, state)
				}
				failStatement(t, 1, 1, &mysql.MySQLError{Number: 1213, Message: "Deadlock found when trying to get lock"})
				require.ErrorIs(t, save("busy"), ErrChannelSaveWithdrawn)
				stopFailing()
				require.Equal(t, 1, attempts)
				assert.False(t, ChannelSaveRunning("busy"))
				stored, cached := content()
				require.Equal(t, before, stored)
				require.Equal(t, memory, cached)
				requireAbilitiesMatchChannels(t, kind)

				require.NoError(t, save("in time"))
				state, ids, err := WithdrawChannelSave("in time")
				require.NoError(t, err)
				assert.Equal(t, ChannelSaveStored, state)
				assert.Len(t, ids, 1)
				stored, _ = content()
				require.NotEqual(t, before, stored)
			})
		}
	})
}

// idsInStatement is how many channels a statement names in its condition, 0
// when it names none.
func idsInStatement(tx *gorm.DB) (ids []int) {
	where, _ := tx.Statement.Clauses["WHERE"].Expression.(clause.Where)
	for _, expression := range where.Exprs {
		if condition, ok := expression.(clause.Expr); ok {
			for _, value := range condition.Vars {
				if list, ok := value.([]int); ok && len(list) > len(ids) {
					ids = list
				}
			}
		}
	}
	return ids
}

// A change of many channels does not depend on how many the database can take
// in time, or on a channel that cannot be changed: a part that fails gets
// smaller until only the channels at fault are left, and the error names them.
// A database that is gone is not asked again for every channel.
func TestChannelBatchGetsAroundWhatFails(t *testing.T) {
	pause := saveRetryPause
	saveRetryPause = func(int) {}
	t.Cleanup(func() { saveRetryPause = pause })
	const channels = 12
	models, groups, tag := "gpt-4o,o3", "vip,svip", "red"
	batches := map[string]struct {
		run     func(ids []int) ([]int, error)
		changed func(channel *Channel) bool
	}{
		"status": {func(ids []int) ([]int, error) {
			return ChangeChannelStatuses(ids, common.ChannelStatusManuallyDisabled, "test")
		}, func(channel *Channel) bool { return channel.Status == common.ChannelStatusManuallyDisabled }},
		"disable by tag": {func([]int) ([]int, error) { return DisableChannelByTag("blue") },
			func(channel *Channel) bool { return channel.Status == common.ChannelStatusManuallyDisabled }},
		"tag": {func(ids []int) ([]int, error) { return BatchSetChannelTag(ids, &tag) },
			func(channel *Channel) bool { return channel.GetTag() == "red" }},
		"tag edit": {func([]int) ([]int, error) {
			return EditChannelByTag("blue", nil, nil, &models, &groups, nil, nil, nil, nil)
		}, func(channel *Channel) bool { return channel.Models == models }},
		"delete": {BatchDeleteChannels, func(channel *Channel) bool { return channel == nil }},
	}
	forEachChannelCacheDatabase(t, func(t *testing.T, _ string) {
		holdChannelReloads(t)
		var statements int
		var fail func(ids []int) error
		callback := func(tx *gorm.DB) {
			statements++
			if fail != nil {
				_ = tx.AddError(fail(idsInStatement(tx)))
			}
		}
		require.NoError(t, DB.Callback().Query().Before("gorm:query").Register("test:batch", callback))
		require.NoError(t, DB.Callback().Update().Before("gorm:update").Register("test:batch", callback))
		require.NoError(t, DB.Callback().Delete().Before("gorm:delete").Register("test:batch", callback))
		for name, batch := range batches {
			for _, tc := range []struct {
				name       string
				fail       func(ids []int) error
				unsaved    []int
				statements int
				reasons    string
			}{
				{name: "too many at once for the line", fail: func(ids []int) error {
					if len(ids) > 5 {
						return errNoAnswer
					}
					return nil
				}},
				{name: "two rows locked by somebody else", unsaved: []int{82003, 82008}, reasons: `[{"key":"{{channels}}: {{reason}}","params":{"channels":"#82003, #82008",
					"reason":{"key":"The database was busy or did not answer. Nothing was saved, please try again"}}}]`, fail: func(ids []int) error {
					if slices.Contains(ids, 82003) || slices.Contains(ids, 82008) {
						return errNoAnswer
					}
					return nil
				}},
				{name: "a row that cannot be written", unsaved: []int{82011}, reasons: `[{"key":"{{channels}}: {{reason}}","params":{"channels":"#82011","reason":"disk full"}}]`, fail: func(ids []int) error {
					if slices.Contains(ids, 82011) {
						return errors.New("disk full")
					}
					return nil
				}},
				{name: "no connection", statements: 12, fail: func(ids []int) error {
					if len(ids) > 0 {
						return driver.ErrBadConn
					}
					return nil
				}, unsaved: []int{82001, 82002, 82003, 82004, 82005, 82006, 82007, 82008, 82009, 82010, 82011, 82012}},
			} {
				t.Run(name+"/"+tc.name, func(t *testing.T) {
					fail = nil
					for _, table := range []string{"abilities", "channels", "system_tasks"} {
						require.NoError(t, DB.Exec("DELETE FROM "+table).Error)
					}
					rows, ids, blue := make([]Channel, channels), make([]int, channels), "blue"
					for i := range rows {
						ids[i] = 82001 + i
						rows[i] = Channel{Id: ids[i], Name: "batch", Key: "sk", Status: common.ChannelStatusEnabled, Models: "gpt-4o,claude-sonnet-4", Group: "default,vip", Tag: &blue}
					}
					rows = append(rows, Channel{Id: 82099, Name: "not in the batch", Key: "sk", Status: common.ChannelStatusEnabled, Models: "gpt-4o", Group: "default"})
					require.NoError(t, BatchInsertChannels(rows))
					statements, fail = 0, tc.fail
					saved, err := batch.run(ids)
					fail = nil

					want := slices.DeleteFunc(slices.Clone(ids), func(id int) bool { return slices.Contains(tc.unsaved, id) })
					assert.ElementsMatch(t, want, saved)
					if len(tc.unsaved) == 0 {
						require.NoError(t, err)
					} else {
						require.Error(t, err)
						var message *common.Message
						require.ErrorAs(t, err, &message)
						if len(tc.unsaved) == channels {
							assert.Equal(t, "The database was busy or did not answer. Nothing was saved, please try again", message.Key)
						}
						for _, id := range ids {
							named := len(tc.unsaved) < channels && slices.Contains(tc.unsaved, id)
							assert.Equal(t, named, strings.Contains(err.Error(), fmt.Sprintf("#%d", id)), "%d in: %s", id, err)
						}
						if tc.reasons != "" {
							// What the console translates.
							encoded, err := common.Marshal(message.Params["errors"])
							require.NoError(t, err)
							assert.JSONEq(t, tc.reasons, string(encoded))
						}
					}
					if tc.statements > 0 {
						assert.LessOrEqual(t, statements, tc.statements)
					}
					for _, id := range ids {
						var stored *Channel
						if found, err := GetChannelById(id, true); err == nil {
							stored = found
						}
						assert.Equal(t, !slices.Contains(tc.unsaved, id), batch.changed(stored), "channel %d", id)
					}
					requireAbilitiesMatchChannels(t, name)
					afterSave := cachedChannels(t)
					require.NoError(t, loadChannelCache())
					require.Equal(t, cachedChannels(t), afterSave)
				})
			}
		}
	})
}

// The channels of a batch share a transaction as long as the database gets
// through it in time: a hundred of them, or fewer when they have many
// abilities.
func TestBatchPartsFollowTheAbilities(t *testing.T) {
	small, large := batchChannel{ModelCount: 60, GroupCount: 5}, batchChannel{ModelCount: 900, GroupCount: 10}
	for _, tc := range []struct {
		name  string
		sizes []batchChannel
		want  []int
	}{
		{name: "none"},
		{name: "few abilities", sizes: slices.Repeat([]batchChannel{{ModelCount: 1, GroupCount: 1}}, 250), want: []int{100, 100, 50}},
		{name: "usual channels", sizes: slices.Repeat([]batchChannel{small}, 100), want: []int{66, 34}},
		{name: "many models", sizes: slices.Repeat([]batchChannel{large}, 5), want: []int{2, 2, 1}},
		{name: "one channel is more than a part holds", sizes: []batchChannel{small, {ModelCount: 3000, GroupCount: 10}, small}, want: []int{1, 1, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var ids, got []int
			for i := range tc.sizes {
				tc.sizes[i].ID = i + 1
				ids = append(ids, i+1)
			}
			parts := batchParts(tc.sizes, batchChannel.abilities)
			for _, part := range parts {
				got = append(got, len(part))
			}
			assert.Equal(t, tc.want, got)
			assert.Equal(t, ids, slices.Concat(parts...))
		})
	}
}

// A save lasts as long as the database answers its statements. One statement
// without an answer ends the attempt, and a part of a batch at once.
func TestSaveWaitsForEveryAnswer(t *testing.T) {
	limit, pause := saveAnswerLimit, saveRetryPause
	saveAnswerLimit, saveRetryPause = time.Second, func(int) {}
	t.Cleanup(func() { saveAnswerLimit, saveRetryPause = limit, pause })
	forEachChannelCacheDatabase(t, func(t *testing.T, dialect string) {
		if dialect == "sqlite" {
			t.Skip("SQLite runs in this process")
		}
		wait := map[string]string{"mysql": "SELECT SLEEP(?)", "postgres": "SELECT pg_sleep(?)"}[dialect]
		neverStored := func(*gorm.DB) (bool, error) { return false, nil }
		storeTestChannels(t)
		rename := func(tx *gorm.DB, name string) error {
			return tx.Model(&Channel{}).Where("id = ?", 81001).Update("name", name).Error
		}
		require.NoError(t, runSave(context.Background(), func(tx *gorm.DB) error {
			for range 4 {
				if err := tx.Exec(wait, 0.3).Error; err != nil {
					return err
				}
			}
			return rename(tx, "slow but steady")
		}, neverStored))

		for name, tc := range map[string]struct {
			run      func(ctx context.Context, save func(tx *gorm.DB) error, stored func(db *gorm.DB) (bool, error)) error
			attempts int
		}{"save": {runSave, saveAttempts}, "part of a batch": {runSavePart, 1}} {
			attempts := 0
			err := tc.run(context.Background(), func(tx *gorm.DB) error {
				attempts++
				if err := rename(tx, "half done"); err != nil {
					return err
				}
				return tx.Exec(wait, 30).Error
			}, neverStored)
			require.ErrorIs(t, err, errNoAnswer, name)
			var message *common.Message
			require.ErrorAs(t, err, &message)
			assert.Equal(t, tc.attempts, attempts, name)
		}
		var stored Channel
		require.NoError(t, DB.First(&stored, 81001).Error)
		assert.Equal(t, "slow but steady", stored.Name)
	})
}

// An automatic disable takes a channel out of selection before the database
// answers and holds no lock meanwhile: other channels, other status changes
// and the key choice of the same channel go on. When it cannot be stored, a
// reload brings the channel back and the next failure tries again.
func TestAutomaticDisableDoesNotWaitForTheDatabase(t *testing.T) {
	useMemoryChannelCache(t)
	storeTestChannels(t)
	InitChannelCache()
	_, err := GetRandomSatisfiedChannel("vip", "gpt-4o", 0, nil) // reads the quota limits once
	require.NoError(t, err)
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	require.NoError(t, DB.Callback().Update().Before("gorm:update").Register("test:slow_update", func(tx *gorm.DB) {
		if tx.Statement.Table == "channels" && calls.Add(1) == 1 {
			close(entered)
			<-release
			_ = tx.AddError(errors.New("connection lost for good"))
		}
	}))
	t.Cleanup(func() { _ = DB.Callback().Update().Remove("test:slow_update") })
	first := make(chan bool, 1)
	go func() { first <- UpdateChannelStatus(81001, "sk-one", common.ChannelStatusAutoDisabled, "failing") }()
	<-entered

	var selected *Channel
	selected, err = GetRandomSatisfiedChannel("vip", "gpt-4o", 0, nil)
	require.NoError(t, err)
	assert.Nil(t, selected, "the failing channel is out at once")
	other, err := GetRandomSatisfiedChannel("default", "gpt-4o", 0, nil)
	require.NoError(t, err)
	require.NotNil(t, other)
	key, _, keyErr := other.GetNextEnabledKey()
	require.Nil(t, keyErr)
	assert.Equal(t, "sk-a", key)
	assert.False(t, UpdateChannelStatus(81001, "sk-one", common.ChannelStatusAutoDisabled, "failing"), "a second failure has nothing to do")
	assert.EqualValues(t, 1, calls.Load())

	close(release)
	require.False(t, <-first, "it could not be stored")
	InitChannelCache() // the reload it asked for, or one after it
	selected, err = GetRandomSatisfiedChannel("vip", "gpt-4o", 0, nil)
	require.NoError(t, err)
	require.NotNil(t, selected, "the database still has the channel enabled")
	require.True(t, UpdateChannelStatus(81001, "sk-one", common.ChannelStatusAutoDisabled, "failing"))
	stored, err := GetChannelById(81001, true)
	require.NoError(t, err)
	assert.Equal(t, common.ChannelStatusAutoDisabled, stored.Status)
	requireAbilitiesMatchChannels(t, "disabled")
}

// A reload under way has read the row of a channel that another node just
// edited when this node takes a key, or the channel, out of service. Both
// survive: the edit, which no other task will bring again, and the disable,
// whether the database has it before the reload ends or after.
func TestAutomaticDisableDuringAReloadKeepsTheEditOfAnotherNode(t *testing.T) {
	useMemoryChannelCache(t)
	for _, key := range []string{"sk-a", ""} {
		for _, storedFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("key=%q, stored before the reload ends=%t", key, storedFirst), func(t *testing.T) {
				storeTestChannels(t)
				InitChannelCache()
				var held atomic.Int32
				entered, release := make(chan struct{}), make(chan struct{})
				require.NoError(t, DB.Callback().Query().After("gorm:query").Register("test:hold_reload", func(tx *gorm.DB) {
					if _, all := tx.Statement.Dest.(*[]*Channel); all && len(tx.Statement.Clauses["WHERE"].Name) == 0 && held.Add(1) == 1 {
						close(entered)
						<-release
					}
				}))
				writing, write := make(chan struct{}), make(chan struct{})
				endReload, endWrite := sync.OnceFunc(func() { close(release) }), sync.OnceFunc(func() { close(write) })
				t.Cleanup(func() {
					endReload()
					endWrite()
					WaitForChannelReloads()
					_ = DB.Callback().Query().Remove("test:hold_reload")
					_ = DB.Callback().Update().Remove("test:hold_write")
				})

				url, priority := "https://new.example.com", int64(1)
				require.NoError(t, DB.Model(&Channel{}).Where("id = ?", 81002).Updates(map[string]any{"models": "m-new", "priority": priority, "base_url": url}).Error)
				reload := requestChannelReload()
				<-entered
				require.NoError(t, DB.Callback().Update().Before("gorm:update").Register("test:hold_write", func(tx *gorm.DB) {
					if tx.Statement.Table == "channels" && !storedFirst {
						close(writing)
						<-write
					}
				}))
				disabled := make(chan bool, 1)
				go func() { disabled <- UpdateChannelStatus(81002, key, common.ChannelStatusAutoDisabled, "failing") }()
				check := func() {
					t.Helper()
					cached, err := CacheGetChannel(81002)
					require.NoError(t, err)
					assert.Equal(t, "m-new", cached.Models)
					assert.Equal(t, priority, cached.GetPriority())
					assert.Equal(t, url, cached.GetBaseURL())
					old, err := GetRandomSatisfiedChannel("default", "claude-sonnet-4", 0, nil)
					require.NoError(t, err)
					require.NotNil(t, old, "the other channel")
					assert.Equal(t, 81001, old.Id)
					selected, err := GetRandomSatisfiedChannel("default", "m-new", 0, nil)
					require.NoError(t, err)
					if key == "" {
						assert.Nil(t, selected)
						return
					}
					require.NotNil(t, selected)
					assert.Equal(t, common.ChannelStatusAutoDisabled, cached.ChannelInfo.MultiKeyStatusList[0])
					next, _, keyErr := selected.GetNextEnabledKey()
					require.Nil(t, keyErr)
					assert.Equal(t, "sk-b", next)
				}
				if storedFirst {
					require.True(t, <-disabled)
					endReload()
					<-reload.done
					check()
				} else {
					<-writing
					endReload()
					<-reload.done
					check()
					endWrite()
					require.True(t, <-disabled)
				}
				check()
				WaitForChannelReloads()
				assert.EqualValues(t, 1, held.Load(), "no other reload was needed")
				InitChannelCache()
				check()
			})
		}
	}
}

// Reloads run one at a time; all requests that come while one runs lead to
// exactly one more. What this node saves while a reload has already read the
// database stays in memory when that reload ends.
func TestReloadsAreSharedAndKeepNewerSaves(t *testing.T) {
	useMemoryChannelCache(t)
	storeTestChannels(t)
	InitChannelCache()
	entered, release := make(chan struct{}), make(chan struct{})
	var loads, atOnce atomic.Int32
	isLoad := func(tx *gorm.DB) bool {
		_, all := tx.Statement.Dest.(*[]*Channel)
		return all && len(tx.Statement.Clauses["WHERE"].Name) == 0
	}
	require.NoError(t, DB.Callback().Query().After("gorm:query").Register("test:hold_reload", func(tx *gorm.DB) {
		if !isLoad(tx) {
			return
		}
		if assert.EqualValues(t, 1, atOnce.Add(1)); loads.Add(1) == 1 {
			close(entered)
			<-release
		}
		atOnce.Add(-1)
	}))
	t.Cleanup(func() { _ = DB.Callback().Query().Remove("test:hold_reload") })

	ReloadChannelCacheInBackground()
	<-entered
	require.NoError(t, (&Channel{Id: 81001, Models: "saved-meanwhile"}).Update())
	require.NoError(t, (&Channel{Id: 81002}).Delete())
	for range 5 {
		ReloadChannelCacheInBackground()
	}
	last := requestChannelReload()
	running := channelReloads.running
	close(release)
	<-running.done
	assert.Equal(t, []string{"saved-meanwhile"}, GetEnabledModelsCached(), "the older read does not undo the saves")
	_, err := CacheGetChannel(81002)
	assert.Error(t, err)
	<-last.done
	assert.EqualValues(t, 2, loads.Load(), "one reload for all requests")
	assert.Equal(t, []string{"saved-meanwhile"}, GetEnabledModelsCached())
}

// The repair writes what differs and nothing else, so nobody ever finds the
// table empty: a second run changes nothing.
func TestFixAbilityWritesOnlyDifferences(t *testing.T) {
	forEachChannelCacheDatabase(t, func(t *testing.T, _ string) {
		storeTestChannels(t)
		wrong := int64(77)
		require.NoError(t, DB.Where("channel_id = ? AND model = ?", 81001, "claude-sonnet-4").Delete(&Ability{}).Error)
		require.NoError(t, DB.Create(&[]Ability{
			{Group: "default", Model: "left-over", ChannelId: 81001, Enabled: true},
			{Group: "default", Model: "gone", ChannelId: 80000, Enabled: true},
		}).Error)
		require.NoError(t, DB.Model(&Ability{}).Where("channel_id = ?", 81002).Update("priority", wrong).Error)
		var deleted, written atomic.Int64
		WaitForChannelReloads()
		require.NoError(t, DB.Callback().Delete().After("gorm:delete").Register("test:count_deleted", func(tx *gorm.DB) { deleted.Add(tx.RowsAffected) }))
		count := func(tx *gorm.DB) {
			if tx.Statement.Table == "abilities" {
				written.Add(1)
			}
		}
		require.NoError(t, DB.Callback().Create().After("gorm:create").Register("test:count_created", count))
		require.NoError(t, DB.Callback().Update().After("gorm:update").Register("test:count_updated", count))
		t.Cleanup(func() {
			_ = DB.Callback().Delete().Remove("test:count_deleted")
			_ = DB.Callback().Create().Remove("test:count_created")
			_ = DB.Callback().Update().Remove("test:count_updated")
		})

		fixed, failed, err := FixAbility()
		require.NoError(t, err)
		assert.Equal(t, 2, fixed)
		assert.Zero(t, failed)
		requireAbilitiesMatchChannels(t, "repaired")
		assert.EqualValues(t, 2, deleted.Load(), "the left-over and the orphan only")

		deleted.Store(0)
		written.Store(0)
		_, _, err = FixAbility()
		require.NoError(t, err)
		assert.Zero(t, deleted.Load()+written.Load())
	})
}

// channels.group held 64 characters. The migration widens it once, keeps the
// data and its default, and can run at every start.
func TestMigrateChannelGroupLength(t *testing.T) {
	forEachChannelCacheDatabase(t, func(t *testing.T, dialect string) {
		if dialect == "sqlite" {
			t.Skip("SQLite keeps no length")
		}
		narrow := "ALTER TABLE channels MODIFY COLUMN `group` varchar(64) DEFAULT 'default'"
		if dialect == "postgres" {
			narrow = `ALTER TABLE channels ALTER COLUMN "group" TYPE varchar(64)`
		}
		require.NoError(t, DB.Exec(narrow).Error)
		require.NoError(t, (&Channel{Id: 82001, Name: "old", Models: "m", Group: "default,vip"}).Insert())
		names := make([]string, 60)
		for i := range names {
			names[i] = fmt.Sprintf("group-%02d", i)
		}
		long := strings.Join(names, ",")
		require.Error(t, (&Channel{Id: 82001, Group: long}).Update())
		for range 2 {
			require.NoError(t, migrateChannelGroupLength())
		}
		columns, err := DB.Migrator().ColumnTypes(&Channel{})
		require.NoError(t, err)
		index := slices.IndexFunc(columns, func(column gorm.ColumnType) bool { return column.Name() == "group" })
		length, _ := columns[index].Length()
		assert.EqualValues(t, ChannelGroupMaxLength, length)
		value, _ := columns[index].DefaultValue()
		assert.Contains(t, value, "default")
		stored, err := GetChannelById(82001, true)
		require.NoError(t, err)
		assert.Equal(t, "default,vip", stored.Group)
		require.NoError(t, (&Channel{Id: 82001, Group: long}).Update())
		requireAbilitiesMatchChannels(t, "long group list")
		assert.Error(t, (&Channel{Id: 82001, Group: long + "," + strings.Repeat("g", 65)}).Update(), "one group is longer than its column")
		assert.Error(t, (&Channel{Id: 82001, Group: strings.Repeat(long+",", 3)}).Update())
	})
}
