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
	// The count and the statistics of one user.
	{"idx_logs_user_usage", "user_id, created_at, id, type, quota, prompt_tokens, completion_tokens"},
	// The statistics of all users.
	{"idx_logs_time_usage", "created_at, type, quota, prompt_tokens, completion_tokens"},
	// The charged requests of a user without output (findEmptyRefundLogs).
	{"idx_logs_user_empty", "user_id, type, completion_tokens, id"},
}

// BuildLargeLogIndexes adds the missing largeLogIndexes while the servers go on
// writing logs, and returns their names. It calls progress every few seconds.
func BuildLargeLogIndexes(progress func(elapsed time.Duration)) ([]string, error) {
	if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		return nil, errors.New(common.LogText("usage logs in ClickHouse need no index"))
	}
	db := LOG_DB.Session(&gorm.Session{PrepareStmt: false})
	started, done := time.Now(), make(chan struct{})
	defer close(done)
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				progress(time.Since(started))
			}
		}
	}()

	if common.UsingLogDatabase(common.DatabaseTypeMySQL) {
		return buildMySQLLogIndexes(db)
	}
	var built []string
	for _, index := range largeLogIndexes {
		if db.Migrator().HasIndex(&Log{}, index.name) {
			continue
		}
		if !common.UsingLogDatabase(common.DatabaseTypePostgreSQL) {
			if err := db.Exec("CREATE INDEX " + index.name + " ON logs (" + index.columns + ")").Error; err != nil {
				return built, err
			}
		} else if err := db.Exec("CREATE INDEX CONCURRENTLY " + index.name + " ON logs (" + index.columns + ")").Error; err != nil {
			// It leaves an index behind that is written but never used.
			return built, errors.Join(err, db.Exec("DROP INDEX CONCURRENTLY IF EXISTS "+index.name).Error)
		}
		built = append(built, index.name)
	}
	return built, nil
}

// buildMySQLLogIndexes adds the missing indexes in one statement, which reads
// the table once and only locks it for a moment when it begins and ends. While
// it waits for that lock behind a long query, every other query of the logs
// waits behind it, so it gives up soon and tries again. MySQL goes on with the
// statement when the connection is lost, or this program stopped.
func buildMySQLLogIndexes(db *gorm.DB) ([]string, error) {
	const statementStart, lockWaitTimeout = "ALTER TABLE logs ADD INDEX ", 1205
	missing := func() (names []string, statement string) {
		var parts []string
		for _, index := range largeLogIndexes {
			if !db.Migrator().HasIndex(&Log{}, index.name) {
				names = append(names, index.name)
				parts = append(parts, index.name+" ("+index.columns+")")
			}
		}
		return names, statementStart + strings.Join(parts, ", ADD INDEX ") + ", ALGORITHM=INPLACE, LOCK=NONE"
	}
	waitForRunning := func() error {
		for {
			var count int64
			if err := db.Raw("SELECT COUNT(*) FROM information_schema.processlist WHERE db = DATABASE() AND info LIKE ?", statementStart+"%").Scan(&count).Error; err != nil || count == 0 {
				return err
			}
			time.Sleep(3 * time.Second)
		}
	}
	names, _ := missing()
	for attempt := 1; ; attempt++ {
		// Another run, or one that lost its connection.
		if err := waitForRunning(); err != nil {
			return nil, err
		}
		left, statement := missing()
		if len(left) == 0 {
			return names, nil
		}
		err := db.Connection(func(tx *gorm.DB) error {
			if err := tx.Exec("SET SESSION lock_wait_timeout = 5").Error; err != nil {
				return err
			}
			defer tx.Exec("SET SESSION lock_wait_timeout = DEFAULT")
			return tx.Exec(statement).Error
		})
		if err == nil {
			return names, nil
		}
		var mysqlErr *mysql.MySQLError
		refused := errors.As(err, &mysqlErr) && mysqlErr.Number != lockWaitTimeout
		if refused || attempt == 10 {
			return nil, err
		}
		time.Sleep(3 * time.Second)
	}
}
