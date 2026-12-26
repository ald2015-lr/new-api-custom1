package model

import (
	"errors"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"

	"github.com/go-sql-driver/mysql"
	"gorm.io/gorm"
)

// largeIndex is an index that answers what the pages ask of a table from the
// index alone.
type largeIndex struct {
	table, name, columns string
	// Measured on MySQL 8.0 with short names, and some room for longer ones;
	// the indexes grow as they fill up.
	bytesPerRow int64
}

// largeIndexes are no part of the migration: on a large table they take minutes
// to build, and a start would wait for them. BuildLargeIndexes adds them.
// Without them the pages show the same, only later.
var largeIndexes = []largeIndex{
	// The charged requests of a user without output (findEmptyRefundLogs).
	{"logs", "idx_logs_user_empty", "user_id, type, completion_tokens, id", 60},
	// The count, the page and the statistics of one user, with each filter.
	{"logs", "idx_logs_user_usage", "user_id, created_at, id, type, quota, prompt_tokens, completion_tokens, channel_id, model_name, token_name, #group", 220},
	// The statistics of all users.
	{"logs", "idx_logs_time_usage", "created_at, type, quota, prompt_tokens, completion_tokens", 90},
	// The dashboard of all users, the rankings and the order of the model square.
	{"quota_data", "idx_quota_data_time_usage", "created_at, model_name, count, quota, token_used, cache_read_tokens, cache_creation_tokens", 130},
	// The dashboard of one user, and of the top users.
	{"quota_data", "idx_quota_data_user_usage", "user_id, created_at, model_name, username, count, quota, token_used, cache_read_tokens, cache_creation_tokens", 160},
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

// LargeIndexPlan is what BuildLargeIndexes has to do.
type LargeIndexPlan struct {
	Missing   []string
	Logs      int64 // about how many logs there are
	QuotaData int64 // about how many rows of dashboard data there are
	Bytes     int64 // about how much the missing indexes take
}

// PlanLargeIndexes returns the missing largeIndexes and what they cost.
func PlanLargeIndexes() (LargeIndexPlan, error) {
	var plan LargeIndexPlan
	rows := map[string]*int64{"logs": &plan.Logs, "quota_data": &plan.QuotaData}
	counted := map[string]bool{}
	for _, index := range largeIndexes {
		db, _, ok := index.database()
		if !ok {
			continue
		}
		if !counted[index.table] {
			counted[index.table] = true
			if err := db.Table(index.table).Select("COALESCE(MAX(id) - MIN(id) + 1, 0)").Scan(rows[index.table]).Error; err != nil {
				return plan, err
			}
		}
		exists, err := index.exists()
		if err != nil {
			return plan, err
		}
		if !exists {
			plan.Missing = append(plan.Missing, index.name)
			plan.Bytes += *rows[index.table] * index.bytesPerRow
		}
	}
	return plan, nil
}

// exists reports whether the index is there and in use: PostgreSQL keeps an
// index whose build failed, but never reads it.
func (index largeIndex) exists() (bool, error) {
	db, databaseType, _ := index.database()
	if databaseType != common.DatabaseTypePostgreSQL {
		var model any = &Log{}
		if index.table == "quota_data" {
			model = &QuotaData{}
		}
		return db.Migrator().HasIndex(model, index.name), nil
	}
	var count int64
	err := db.Raw("SELECT COUNT(*) FROM pg_index WHERE indexrelid = to_regclass(?) AND indisvalid", index.name).Scan(&count).Error
	return count > 0, err
}

// BuildLargeIndexes adds the missing largeIndexes one after the other, while
// the servers go on writing. It calls started before each of them, progress
// every few seconds, and waiting while it does not begin because of a long
// query.
func BuildLargeIndexes(started func(name string), progress func(elapsed time.Duration), waiting func(query string, elapsed time.Duration)) error {
	plan, err := PlanLargeIndexes()
	if err != nil || len(plan.Missing) == 0 {
		return err
	}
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
		if _, _, ok := index.database(); !ok {
			continue
		}
		if exists, err := index.exists(); err != nil {
			return err
		} else if exists {
			continue
		}
		started(index.name)
		if err := index.build(waiting); err != nil {
			return err
		}
	}
	return nil
}

func (index largeIndex) build(waiting func(query string, elapsed time.Duration)) error {
	db, databaseType, _ := index.database()
	db = db.Session(&gorm.Session{PrepareStmt: false})
	target := index.name + " ON " + index.table + " (" + strings.ReplaceAll(index.columns, "#group", logGroupCol) + ")"
	switch databaseType {
	case common.DatabaseTypeMySQL:
		return index.buildMySQL(db, "CREATE INDEX "+target+" ALGORITHM=INPLACE LOCK=NONE", waiting)
	case common.DatabaseTypePostgreSQL:
		// What a failed build left behind.
		if err := db.Exec("DROP INDEX CONCURRENTLY IF EXISTS " + index.name).Error; err != nil {
			return err
		}
		return db.Exec("CREATE INDEX CONCURRENTLY " + target).Error
	default:
		return db.Exec("CREATE INDEX " + target).Error
	}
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

// buildMySQL runs statement, which only locks the table for a moment when it
// begins and ends. While it waits for that lock behind a long query, every
// other query of the table waits behind it, also the writes. So it waits for
// long queries to end before it begins, and gives up soon when one is there
// all the same. MySQL goes on with the statement when the connection is lost, or
// this program stopped.
func (index largeIndex) buildMySQL(db *gorm.DB, statement string, waiting func(query string, elapsed time.Duration)) error {
	const lockWaitTimeout = 1205
	for attempt := 1; ; attempt++ {
		if err := index.waitForQueries(db, waiting); err != nil {
			return err
		}
		if exists, err := index.exists(); err != nil || exists {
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
		var mysqlErr *mysql.MySQLError
		refused := errors.As(err, &mysqlErr) && mysqlErr.Number != lockWaitTimeout
		if refused || attempt == 5 {
			return err
		}
		time.Sleep(3 * time.Second)
	}
}
