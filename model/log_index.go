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
// and progress every few seconds.
func BuildLargeLogIndexes(started func(name string), progress func(elapsed time.Duration)) error {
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
		if err := buildLogIndex(index.name, index.columns); err != nil {
			return err
		}
	}
	return nil
}

func buildLogIndex(name string, columns string) error {
	db := LOG_DB.Session(&gorm.Session{PrepareStmt: false})
	target := name + " ON logs (" + strings.ReplaceAll(columns, "#group", logGroupCol) + ")"
	switch {
	case common.UsingLogDatabase(common.DatabaseTypeMySQL):
		return buildMySQLLogIndex(db, name, "CREATE INDEX "+target+" ALGORITHM=INPLACE LOCK=NONE")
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

// buildMySQLLogIndex runs statement, which only locks the logs for a moment
// when it begins and ends. While it waits for that lock behind a long query,
// every other query of the logs waits behind it, so it gives up soon and tries
// again. MySQL goes on with the statement when the connection is lost, or this
// program stopped.
func buildMySQLLogIndex(db *gorm.DB, name string, statement string) error {
	const lockWaitTimeout = 1205
	for attempt := 1; ; attempt++ {
		// Another run, or one that lost its connection.
		for {
			var running int64
			if err := db.Raw("SELECT COUNT(*) FROM information_schema.processlist WHERE db = DATABASE() AND info LIKE ?", "CREATE INDEX idx_logs_%").Scan(&running).Error; err != nil {
				return err
			}
			if running == 0 {
				break
			}
			time.Sleep(3 * time.Second)
		}
		if exists, err := hasLogIndex(name); err != nil || exists {
			return err
		}
		err := db.Connection(func(tx *gorm.DB) error {
			if err := tx.Exec("SET SESSION lock_wait_timeout = 10").Error; err != nil {
				return err
			}
			defer tx.Exec("SET SESSION lock_wait_timeout = DEFAULT")
			return tx.Exec(statement).Error
		})
		if err == nil {
			return nil
		}
		var mysqlErr *mysql.MySQLError
		refused := errors.As(err, &mysqlErr) && mysqlErr.Number != lockWaitTimeout
		if refused || attempt == 10 {
			return err
		}
		time.Sleep(3 * time.Second)
	}
}
