package model

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"

	"github.com/go-sql-driver/mysql"
	"gorm.io/gorm"
)

// largeIndex is an index that answers what the pages ask of a table from the
// index alone, or finds the newest logs of one value of a filter.
type largeIndex struct {
	table, name, columns string
	// Measured on MySQL 8.0 with short names, and some room for longer ones;
	// the indexes grow as they fill up.
	bytesPerRow int64
	// replaces is set for an index that the migration made of other columns
	// before, mostly the first alone: about how much that one takes per row. The name stays the
	// same. The migration looks for an index by its name only, so neither this
	// version nor an older one builds anything at its start.
	replaces int64
}

// largeIndexes are no part of the migration: on a large table they take minutes
// to build, and a start would wait for them. BuildLargeIndexes adds them.
// Without them the pages show the same, only later.
var largeIndexes = []largeIndex{
	// The charged requests of a user without output (findEmptyRefundLogs).
	{"logs", "idx_logs_user_empty", "user_id, type, completion_tokens, id", 60, 0},
	// The count, the page and the statistics of one user, with each filter.
	{"logs", "idx_logs_user_usage", "user_id, created_at, id, type, quota, prompt_tokens, completion_tokens, channel_id, model_name, token_name, #group", 220, 0},
	// The statistics of all users.
	{"logs", "idx_logs_time_usage", "created_at, type, quota, prompt_tokens, completion_tokens", 90, 0},
	// The newest logs of a channel, a model and so on, also of one type or one
	// user, and their quota. A new table gets them from the tags of Log.
	{"logs", "idx_logs_channel_id", "channel_id, created_at, id, type, user_id, quota", 85, 35},
	{"logs", "idx_logs_model_name", "model_name, created_at, id, type, user_id, quota", 100, 50},
	{"logs", "idx_logs_group", "#group, created_at, id, type, user_id, quota", 90, 35},
	{"logs", "idx_logs_token_name", "token_name, created_at, id, type, user_id, quota", 90, 35},
	{"logs", "idx_logs_username", "username, created_at, id, type, quota", 85, 40},
	{"logs", "index_username_model_name", "model_name, channel_id, created_at, id, type", 90, 65},
	{"logs", "idx_created_at_type", "type, created_at, id, user_id", 60, 50},
	// The dashboard of all users, the rankings and the order of the model square.
	{"quota_data", "idx_quota_data_time_usage", "created_at, model_name, count, quota, token_used, cache_read_tokens, cache_creation_tokens", 130, 0},
	// The dashboard of one user, and of the top users.
	{"quota_data", "idx_quota_data_user_usage", "user_id, created_at, model_name, username, count, quota, token_used, cache_read_tokens, cache_creation_tokens", 160, 0},
}

// database returns the database of the index and its type. ok is false when it
// has no such indexes.
func (index largeIndex) database() (db *gorm.DB, databaseType common.DatabaseType, ok bool) {
	if index.table == "logs" {
		db, databaseType = LOG_DB, common.LogDatabaseType()
	} else {
		db, databaseType = DB, common.MainDatabaseType()
	}
	return db, databaseType, databaseType != common.DatabaseTypeClickHouse
}

// columnNames returns the columns as tableIndexes does.
func (index largeIndex) columnNames() string {
	return strings.ReplaceAll(index.columns, "#", "")
}

// tableIndexes returns the columns of each index of a table in their order,
// joined by ", ". It leaves out an index whose build failed: PostgreSQL keeps it,
// but never reads it.
func tableIndexes(db *gorm.DB, databaseType common.DatabaseType, table string) (map[string]string, error) {
	var query string
	switch databaseType {
	case common.DatabaseTypeMySQL:
		query = "SELECT index_name AS name, column_name AS col FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = ? ORDER BY index_name, seq_in_index"
	case common.DatabaseTypePostgreSQL:
		query = "SELECT t.relname AS name, a.attname AS col FROM pg_index AS i JOIN pg_class AS t ON t.oid = i.indexrelid CROSS JOIN LATERAL unnest(i.indkey) WITH ORDINALITY AS k(attnum, position) JOIN pg_attribute AS a ON a.attrelid = i.indrelid AND a.attnum = k.attnum WHERE i.indrelid = to_regclass(?) AND i.indisvalid ORDER BY t.relname, k.position"
	default:
		query = "SELECT m.name AS name, i.name AS col FROM sqlite_master AS m, pragma_index_info(m.name) AS i WHERE m.type = 'index' AND m.tbl_name = ? ORDER BY m.name, i.seqno"
	}
	var columns []struct{ Name, Col string }
	if err := db.Raw(query, table).Scan(&columns).Error; err != nil {
		return nil, err
	}
	indexes := map[string]string{}
	for _, column := range columns {
		if before, ok := indexes[column.Name]; ok {
			column.Col = before + ", " + column.Col
		}
		indexes[column.Name] = column.Col
	}
	return indexes, nil
}

// there reports whether an index of the name is there, and whether it is the
// one wanted. What is no replacement is taken as it is.
func (index largeIndex) there(indexes map[string]string) (exists bool, asWanted bool) {
	columns, exists := indexes[index.name]
	return exists, exists && (index.replaces == 0 || columns == index.columnNames())
}

// LargeIndexPlan is what BuildLargeIndexes has to do.
type LargeIndexPlan struct {
	Missing   []string // indexes to add
	Outdated  []string // indexes to build again with more columns
	Logs      int64    // about how many logs there are
	QuotaData int64    // about how many rows of dashboard data there are
	Bytes     int64    // about how much the tables grow
	Free      int64    // about how much free disk the builds need
	Time      time.Duration
}

// largeIndexTime is about how long one of them takes per million rows. Each
// build reads the whole table.
const largeIndexTime = 10 * time.Second

// PlanLargeIndexes returns which largeIndexes are to be built and what they cost.
func PlanLargeIndexes() (LargeIndexPlan, error) {
	var plan LargeIndexPlan
	rows := map[string]*int64{"logs": &plan.Logs, "quota_data": &plan.QuotaData}
	tables := map[string]map[string]string{}
	for _, index := range largeIndexes {
		db, databaseType, ok := index.database()
		if !ok {
			continue
		}
		if tables[index.table] == nil {
			indexes, err := tableIndexes(db, databaseType, index.table)
			if err != nil {
				return plan, err
			}
			tables[index.table] = indexes
			if err := db.Table(index.table).Select("COALESCE(MAX(id) - MIN(id) + 1, 0)").Scan(rows[index.table]).Error; err != nil {
				return plan, err
			}
		}
		exists, asWanted := index.there(tables[index.table])
		if asWanted {
			continue
		}
		size := *rows[index.table] * index.bytesPerRow
		plan.Time += time.Duration(*rows[index.table]) * largeIndexTime / 1_000_000
		// Sorting takes temporary files; the old index goes when the new one is
		// there, and its space is used again.
		plan.Free = max(plan.Free, plan.Bytes+size*5/2)
		plan.Bytes += size
		if exists {
			plan.Outdated = append(plan.Outdated, index.name)
			plan.Bytes -= *rows[index.table] * index.replaces
		} else {
			plan.Missing = append(plan.Missing, index.name)
		}
	}
	return plan, nil
}

// BuildLargeIndexes builds the largeIndexes that are missing or outdated one
// after the other, while the servers go on writing. It calls started before each
// of them, progress every few seconds, and waiting while it does not begin
// because of a long query.
func BuildLargeIndexes(started func(name string), progress func(elapsed time.Duration), waiting func(query string, elapsed time.Duration)) error {
	defer forgetLogIndexes()
	done := make(chan struct{})
	defer close(done)
	go func() {
		begin, ticker := time.Now(), time.NewTicker(5*time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				progress(time.Since(begin))
			}
		}
	}()
	for _, index := range largeIndexes {
		db, databaseType, ok := index.database()
		if !ok {
			continue
		}
		indexes, err := tableIndexes(db, databaseType, index.table)
		if err != nil {
			return err
		}
		exists, asWanted := index.there(indexes)
		if asWanted {
			continue
		}
		started(index.name)
		if err := index.build(exists, waiting); err != nil {
			return err
		}
	}
	return nil
}

// build creates the index. One that replaces another is built beside it under
// a name of its own, and takes its place only when it is ready: the searches go
// on using the old one, and a build that stops does no harm.
func (index largeIndex) build(replace bool, waiting func(query string, elapsed time.Duration)) error {
	db, databaseType, _ := index.database()
	db = db.Session(&gorm.Session{PrepareStmt: false})
	name := index.name
	if replace {
		name += "_new"
	}
	create := "CREATE INDEX " + name + " ON " + index.table + " (" + strings.ReplaceAll(index.columns, "#group", logGroupCol) + ")"
	switch databaseType {
	case common.DatabaseTypeMySQL:
		return index.buildMySQL(db, name, create, waiting)
	case common.DatabaseTypePostgreSQL:
		indexes, err := tableIndexes(db, databaseType, index.table)
		if err != nil {
			return err
		}
		if indexes[name] != index.columnNames() {
			// What a failed build left behind.
			if err := db.Exec("DROP INDEX CONCURRENTLY IF EXISTS " + name).Error; err != nil {
				return err
			}
			if err := db.Exec(strings.Replace(create, "CREATE INDEX", "CREATE INDEX CONCURRENTLY", 1)).Error; err != nil {
				return err
			}
		}
		if !replace {
			return nil
		}
		for attempt := 1; ; attempt++ {
			err = db.Transaction(func(tx *gorm.DB) error {
				// Everything that uses the table waits behind this one.
				if err := tx.Exec("SET LOCAL lock_timeout = '10s'").Error; err != nil {
					return err
				}
				if err := tx.Exec("DROP INDEX " + index.name).Error; err != nil {
					return err
				}
				return tx.Exec("ALTER INDEX " + name + " RENAME TO " + index.name).Error
			})
			if err == nil || attempt == 5 {
				return err
			}
			time.Sleep(3 * time.Second)
		}
	default:
		return db.Transaction(func(tx *gorm.DB) error {
			if replace {
				if err := tx.Exec("DROP INDEX " + index.name).Error; err != nil {
					return err
				}
				create = strings.Replace(create, name, index.name, 1)
			}
			return tx.Exec(create).Error
		})
	}
}

// logIndexes is what usableLogIndexes knows.
var logIndexes struct {
	sync.Mutex
	db      *gorm.DB // whose logs it is about
	readAt  time.Time
	reading bool
	usable  map[string]bool
}

// logIndexesFresh is how soon the pages notice that an index was built.
const logIndexesFresh = time.Minute

// forgetLogIndexes makes the next search look again which indexes are there.
func forgetLogIndexes() {
	logIndexes.Lock()
	defer logIndexes.Unlock()
	logIndexes.db = nil
}

// usableLogIndexes returns which of the largeIndexes of the logs are there with
// all their columns. Only the first call waits for the database.
func usableLogIndexes() map[string]bool {
	logIndexes.Lock()
	defer logIndexes.Unlock()
	db, databaseType := LOG_DB, common.LogDatabaseType()
	if db == nil || databaseType == common.DatabaseTypeClickHouse {
		return nil
	}
	read := func(ctx context.Context) (map[string]bool, error) {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		found, err := tableIndexes(db.WithContext(ctx), databaseType, "logs")
		if err != nil {
			common.SysError(common.LogText("failed to read which indexes the usage logs have: %s", err.Error()))
			return nil, err
		}
		// A new table has this one from the start; large tables have
		// idx_logs_user_usage.
		usable := map[string]bool{"idx_logs_user_id": found["idx_logs_user_id"] == "user_id, created_at, id, type"}
		for _, index := range largeIndexes {
			usable[index.name] = index.table == "logs" && found[index.name] == index.columnNames()
		}
		return usable, nil
	}
	if logIndexes.db != db {
		// Without them the search is slower, no more.
		usable, _ := read(context.Background())
		logIndexes.db, logIndexes.readAt, logIndexes.usable = db, time.Now(), usable
		return usable
	}
	if time.Since(logIndexes.readAt) > logIndexesFresh && !logIndexes.reading {
		logIndexes.reading = true
		go func() {
			usable, err := read(context.Background())
			logIndexes.Lock()
			defer logIndexes.Unlock()
			logIndexes.reading = false
			if logIndexes.db == db {
				logIndexes.readAt = time.Now()
				if err == nil {
					logIndexes.usable = usable
				}
			}
		}()
	}
	return logIndexes.usable
}

// largeIndexPatience is how long an index build waits for the queries that use
// its table before it gives up. Tests lower it.
var largeIndexPatience = 10 * time.Minute

// waitForQueries returns when no query has been using the table of the index
// for some seconds. It fails when that takes longer than largeIndexPatience.
func (index largeIndex) waitForQueries(db *gorm.DB, waiting func(query string, elapsed time.Duration)) error {
	const longQuery = 3 // seconds
	begin := time.Now()
	for {
		var long struct {
			Time int64
			Info string
		}
		if err := db.Raw("SELECT time, LEFT(info, 200) AS info FROM information_schema.processlist WHERE db = DATABASE() AND id <> CONNECTION_ID() AND command <> 'Sleep' AND time >= ? AND info LIKE ? ORDER BY time DESC LIMIT 1", longQuery, "%"+index.table+"%").Scan(&long).Error; err != nil {
			return err
		}
		if long.Info == "" {
			return nil
		}
		if strings.HasPrefix(long.Info, "CREATE INDEX") {
			// Another run, or one that lost its connection, takes its time.
			begin = time.Now()
		} else if time.Since(begin) > largeIndexPatience {
			return errors.New(common.LogText("a query has been using the table for %d seconds: %s", long.Time, long.Info))
		}
		waiting(long.Info, time.Duration(long.Time)*time.Second)
		time.Sleep(3 * time.Second)
	}
}

// buildMySQL creates the index under name, and puts it in the place of
// index.name when that is another one.
func (index largeIndex) buildMySQL(db *gorm.DB, name string, create string, waiting func(query string, elapsed time.Duration)) error {
	const online = " ALGORITHM=INPLACE LOCK=NONE"
	columns := func(name string) (string, error) {
		indexes, err := tableIndexes(db, common.DatabaseTypeMySQL, index.table)
		return indexes[name], err
	}
	if name == index.name {
		return index.alterMySQL(db, create+online, waiting, func() (bool, error) {
			found, err := columns(name)
			return found != "", err
		})
	}
	if found, err := columns(name); err != nil {
		return err
	} else if found != "" && found != index.columnNames() {
		// From another version of the program.
		if err := index.alterMySQL(db, "DROP INDEX "+name+" ON "+index.table+online, waiting, func() (bool, error) {
			found, err := columns(name)
			return found == "", err
		}); err != nil {
			return err
		}
	}
	if err := index.alterMySQL(db, create+online, waiting, func() (bool, error) {
		indexes, err := tableIndexes(db, common.DatabaseTypeMySQL, index.table)
		return indexes[name] != "" || indexes[index.name] == index.columnNames(), err
	}); err != nil {
		return err
	}
	// Both only change the description of the table, together: at no moment is
	// there no index.
	swap := "ALTER TABLE " + index.table + " DROP INDEX " + index.name + ", RENAME INDEX " + name + " TO " + index.name + ", ALGORITHM=INPLACE, LOCK=NONE"
	return index.alterMySQL(db, swap, waiting, func() (bool, error) {
		found, err := columns(index.name)
		return found == index.columnNames(), err
	})
}

// alterMySQL runs statement unless done, which only locks the table for a moment
// when it begins and ends. While it waits for that lock behind a long query,
// every other query of the table waits behind it, also the writes. So it waits
// for long queries to end before it begins, and gives up soon when one is there
// all the same. MySQL goes on with the statement when the connection is lost, or
// this program stopped.
func (index largeIndex) alterMySQL(db *gorm.DB, statement string, waiting func(query string, elapsed time.Duration), done func() (bool, error)) error {
	const lockWaitTimeout = 1205
	for attempt := 1; ; attempt++ {
		if err := index.waitForQueries(db, waiting); err != nil {
			return err
		}
		if finished, err := done(); err != nil || finished {
			return err
		}
		err := db.Connection(func(tx *gorm.DB) error {
			if err := tx.Exec("SET SESSION lock_wait_timeout = 10").Error; err != nil {
				return err
			}
			defer tx.Session(&gorm.Session{NewDB: true}).Exec("SET SESSION lock_wait_timeout = DEFAULT")
			return tx.Exec(statement).Error
		})
		if err == nil {
			return nil
		}
		if finished, _ := done(); finished {
			return nil // another run was faster
		}
		var mysqlErr *mysql.MySQLError
		refused := errors.As(err, &mysqlErr) && mysqlErr.Number != lockWaitTimeout
		if refused || attempt == 5 {
			return err
		}
		time.Sleep(3 * time.Second)
	}
}
