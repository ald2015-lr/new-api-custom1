package model

import (
	"errors"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"

	"github.com/go-sql-driver/mysql"
	"gorm.io/gorm"
)

// largeLogIndexes answer what the pages ask of the usage logs from the index
// alone. They are no part of the migration: on a large table they take minutes
// to build, and a start would wait for them. BuildLargeLogIndexes adds them.
var largeLogIndexes = []struct{ name, columns string }{
	// The charged requests of a user without output (findEmptyRefundLogs).
	{"idx_logs_user_empty", "user_id, type, completion_tokens, id"},
	// The count and the statistics of one user, with each filter.
	{"idx_logs_user_usage", "user_id, created_at, id, type, quota, prompt_tokens, completion_tokens, channel_id, model_name, token_name, #group"},
	// The statistics of all users.
	{"idx_logs_time_usage", "created_at, type, quota, prompt_tokens, completion_tokens"},
}

// LargeLogIndexPlan is what BuildLargeLogIndexes has to do.
type LargeLogIndexPlan struct {
	Missing []string
	Logs    int64 // about how many logs there are
	Bytes   int64 // about how much the missing indexes take
}

// PlanLargeLogIndexes returns the missing largeLogIndexes and what they cost.
func PlanLargeLogIndexes() (LargeLogIndexPlan, error) {
	// Measured on MySQL 8.0 with names of 10 bytes, and some room for longer
	// ones; the indexes grow as they fill up.
	bytesPerLog := map[string]int64{"idx_logs_user_empty": 60, "idx_logs_user_usage": 220, "idx_logs_time_usage": 90}
	var plan LargeLogIndexPlan
	if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		return plan, errors.New(common.LogText("usage logs in ClickHouse need no index"))
	}
	if err := LOG_DB.Model(&Log{}).Select("COALESCE(MAX(id) - MIN(id) + 1, 0)").Scan(&plan.Logs).Error; err != nil {
		return plan, err
	}
	for _, index := range largeLogIndexes {
		exists, err := hasLogIndex(index.name)
		if err != nil {
			return plan, err
		}
		if !exists {
			plan.Missing = append(plan.Missing, index.name)
			plan.Bytes += plan.Logs * bytesPerLog[index.name]
		}
	}
	return plan, nil
}

// hasLogIndex reports whether the index is there and in use: PostgreSQL keeps
// an index whose build failed, but never reads it.
func hasLogIndex(name string) (bool, error) {
	if !common.UsingLogDatabase(common.DatabaseTypePostgreSQL) {
		return LOG_DB.Migrator().HasIndex(&Log{}, name), nil
	}
	var count int64
	err := LOG_DB.Raw("SELECT COUNT(*) FROM pg_index WHERE indexrelid = to_regclass(?) AND indisvalid", name).Scan(&count).Error
	return count > 0, err
}

// BuildLargeLogIndexes adds the missing largeLogIndexes one after the other,
// while the servers go on writing logs. It calls started before each of them,
// progress every few seconds, and waiting while it does not begin because of a
// long query.
func BuildLargeLogIndexes(started func(name string), progress func(elapsed time.Duration), waiting func(query string, elapsed time.Duration)) error {
	plan, err := PlanLargeLogIndexes()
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
	for _, index := range largeLogIndexes {
		if exists, err := hasLogIndex(index.name); err != nil {
			return err
		} else if exists {
			continue
		}
		started(index.name)
		if err := buildLogIndex(index.name, index.columns, waiting); err != nil {
			return err
		}
	}
	return nil
}

func buildLogIndex(name string, columns string, waiting func(query string, elapsed time.Duration)) error {
	db := LOG_DB.Session(&gorm.Session{PrepareStmt: false})
	target := name + " ON logs (" + strings.ReplaceAll(columns, "#group", logGroupCol) + ")"
	switch {
	case common.UsingLogDatabase(common.DatabaseTypeMySQL):
		return buildMySQLLogIndex(db, name, "CREATE INDEX "+target+" ALGORITHM=INPLACE LOCK=NONE", waiting)
	case common.UsingLogDatabase(common.DatabaseTypePostgreSQL):
		// What a failed build left behind.
		if err := db.Exec("DROP INDEX CONCURRENTLY IF EXISTS " + name).Error; err != nil {
			return err
		}
		return db.Exec("CREATE INDEX CONCURRENTLY " + target).Error
	default:
		return db.Exec("CREATE INDEX " + target).Error
	}
}

// logIndexPatience is how long an index build waits for the queries that use the
// logs before it gives up. Tests lower it.
var logIndexPatience = 10 * time.Minute

// waitForLogQueries returns when no query has been using the logs for some
// seconds. It fails when that takes longer than logIndexPatience.
func waitForLogQueries(db *gorm.DB, waiting func(query string, elapsed time.Duration)) error {
	const longQuery = 3 // seconds
	begin := time.Now()
	for {
		var long struct {
			Time int64
			Info string
		}
		if err := db.Raw("SELECT time, LEFT(info, 200) AS info FROM information_schema.processlist WHERE db = DATABASE() AND id <> CONNECTION_ID() AND command <> 'Sleep' AND time >= ? AND info LIKE '%logs%' ORDER BY time DESC LIMIT 1", longQuery).Scan(&long).Error; err != nil {
			return err
		}
		if long.Info == "" {
			return nil
		}
		if strings.HasPrefix(long.Info, "CREATE INDEX") {
			// Another run, or one that lost its connection, takes its time.
			begin = time.Now()
		} else if time.Since(begin) > logIndexPatience {
			return errors.New(common.LogText("a query has been using the usage logs for %d seconds: %s", long.Time, long.Info))
		}
		waiting(long.Info, time.Duration(long.Time)*time.Second)
		time.Sleep(3 * time.Second)
	}
}

// buildMySQLLogIndex runs statement, which only locks the logs for a moment
// when it begins and ends. While it waits for that lock behind a long query,
// every other query of the logs waits behind it, also the writes. So it waits
// for long queries to end before it begins, and gives up soon when one is there
// all the same. MySQL goes on with the statement when the connection is lost, or
// this program stopped.
func buildMySQLLogIndex(db *gorm.DB, name string, statement string, waiting func(query string, elapsed time.Duration)) error {
	const lockWaitTimeout = 1205
	for attempt := 1; ; attempt++ {
		if err := waitForLogQueries(db, waiting); err != nil {
			return err
		}
		if exists, err := hasLogIndex(name); err != nil || exists {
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
