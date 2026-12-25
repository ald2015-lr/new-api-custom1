package model

import (
	"errors"
	"slices"
	"strconv"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"gorm.io/gorm"
)

// emptyRefundImportBatchSize is how many refunds of the old site are imported
// together. Every query waits for the network once, and the server may be far
// from its database, so nothing is asked for one refund at a time.
const emptyRefundImportBatchSize = 100

// EmptyRefundImport is what ImportEmptyRefunds did, or would do.
type EmptyRefundImport struct {
	Refunds   int   // new refunds
	Logs      int   // their requests
	Quota     int64 // their sum
	Existing  int   // refunds imported before
	Revoked   int   // of those, taken back on the old site since
	PaidTwice int   // requests this site had refunded already; left out
	Cleaned   int   // requests whose usage log is gone
	Foreign   int   // requests whose log id does not fit the logs here
	StartTime int64 // the new start time, 0 when it does not change
}

// legacyEmptyRefund is one refund of the old site: the requests one redemption
// code paid back.
type legacyEmptyRefund struct {
	Code      string
	UserId    int
	Active    bool
	CreatedAt int64
	Records   []legacyEmptyRefundRecord
}

func (r *legacyEmptyRefund) status() string {
	if r.Active {
		return EmptyRefundStatusGranted
	}
	return EmptyRefundStatusRevoked
}

type legacyEmptyRefundRecord struct {
	Id              int64
	Code            string
	UserId          int
	Status          int
	CreatedAt       int64
	LogId           int
	RefundQuota     int64
	ModelName       string
	PromptTokens    int
	OriginalLogTime int64
}

// readLegacyEmptyRefunds reads the old site's table once, by primary key, in
// the order of the first record of each code. Asking for one code at a time
// goes through the whole table each time where the code has no usable index.
func readLegacyEmptyRefunds(database string) ([]*legacyEmptyRefund, error) {
	const pageSize = 5000
	var refunds []*legacyEmptyRefund
	byCode := map[string]*legacyEmptyRefund{}
	lastId := int64(0)
	for {
		var page []legacyEmptyRefundRecord
		if err := DB.Raw("SELECT id, COALESCE(NULLIF(redemption_code, ''), CONCAT('record-', id)) AS code, user_id, COALESCE(status, 0) AS status, created_at, log_id, refund_quota, COALESCE(model_name, '') AS model_name, COALESCE(prompt_tokens, 0) AS prompt_tokens, COALESCE(original_log_time, 0) AS original_log_time FROM `"+
			database+"`.`refund_records` WHERE id > ? ORDER BY id LIMIT ?", lastId, pageSize).Scan(&page).Error; err != nil {
			return nil, err
		}
		for _, record := range page {
			refund := byCode[record.Code]
			if refund == nil {
				refund = &legacyEmptyRefund{Code: record.Code, UserId: record.UserId, CreatedAt: record.CreatedAt}
				byCode[record.Code] = refund
				refunds = append(refunds, refund)
			}
			refund.UserId = min(refund.UserId, record.UserId)
			refund.CreatedAt = min(refund.CreatedAt, record.CreatedAt)
			refund.Active = refund.Active || record.Status != 0
			refund.Records = append(refund.Records, record)
		}
		if len(page) < pageSize {
			return refunds, nil
		}
		lastId = page[len(page)-1].Id
	}
}

// ImportEmptyRefunds copies the refunds of the old refund site from its
// database on the same MySQL server, one per redemption code, so that nothing
// it refunded, or revoked, is refunded again. It moves no money: users redeem
// the codes themselves. It can run again; without apply it only counts. When a
// log id does not fit the logs here, the old site served other logs than this
// gateway's, or they were moved, and nothing is imported. progress is told how
// many refunds of the old site were counted, or with imported imported; it may
// be nil.
func ImportEmptyRefunds(database string, apply bool, progress func(imported bool, done, total int)) (EmptyRefundImport, error) {
	var result EmptyRefundImport
	// The old site names a request by its log id, which ClickHouse logs lack.
	if !common.UsingMainDatabase(common.DatabaseTypeMySQL) || common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		return result, errors.New(common.LogText("the import needs the MySQL server the old refund site used, with the usage logs in it"))
	}
	if apply {
		if preview, err := ImportEmptyRefunds(database, false, progress); err != nil || preview.Foreign > 0 {
			return preview, err
		}
	}
	legacyRefunds, err := readLegacyEmptyRefunds(database)
	if err != nil {
		return result, err
	}
	// Logs are only cleaned up by age, so a missing one newer than the oldest
	// left here has another id now, or never was this gateway's.
	var oldestLog int64
	if err := LOG_DB.Model(&Log{}).Where("type = ?", LogTypeConsume).Order("created_at").Limit(1).Select("created_at").Scan(&oldestLog).Error; err != nil {
		return result, err
	}
	done, seen := 0, map[string]struct{}{}
	for batch := range slices.Chunk(legacyRefunds, emptyRefundImportBatchSize) {
		if err := importEmptyRefundBatch(batch, oldestLog, apply, seen, &result); err != nil {
			return result, err
		}
		if done += len(batch); progress != nil {
			progress(apply, done, len(legacyRefunds))
		}
	}

	// Emptying the old site's database moved its start time forward: what it
	// refunded before is not known any more. Without any start time the
	// refund stays off, and no user can search further back than this one.
	var oldStart string
	if err := DB.Raw("SELECT v FROM `" + database + "`.`system_settings` WHERE k = 'log_start_time'").Scan(&oldStart).Error; err != nil {
		return result, err
	}
	current := operation_setting.GetEmptyRefundSetting().StartTime
	start, _ := strconv.ParseInt(oldStart, 10, 64)
	if start = max(start, current); start == 0 {
		start = common.GetTimestamp() - operation_setting.EmptyRefundMaxDays*24*60*60
	}
	if start == current {
		return result, nil
	}
	result.StartTime = start
	if !apply {
		return result, nil
	}
	return result, UpdateOption(operation_setting.EmptyRefundOptionPrefix+"start_time", strconv.FormatInt(start, 10))
}

// importEmptyRefundBatch imports some refunds of the old site and adds them to
// result; without apply it only counts them. seen holds the keys of the
// requests of earlier batches.
func importEmptyRefundBatch(batch []*legacyEmptyRefund, oldestLog int64, apply bool, seen map[string]struct{}, result *EmptyRefundImport) error {
	codes := make([]string, len(batch))
	for i, legacy := range batch {
		codes[i] = legacy.Code
	}
	var imported []EmptyRefund
	if err := DB.Where("legacy_code IN ?", codes).Find(&imported).Error; err != nil {
		return err
	}
	importedByCode := make(map[string]EmptyRefund, len(imported))
	for _, refund := range imported {
		importedByCode[*refund.LegacyCode] = refund
	}
	var added []*legacyEmptyRefund
	var revoked, logIds []int
	for _, legacy := range batch {
		existing, exists := importedByCode[legacy.Code]
		if !exists {
			added = append(added, legacy)
			for _, record := range legacy.Records {
				logIds = append(logIds, record.LogId)
			}
			continue
		}
		result.Existing++
		if existing.Status == EmptyRefundStatusGranted && legacy.status() == EmptyRefundStatusRevoked {
			revoked = append(revoked, existing.Id)
		}
	}
	result.Revoked += len(revoked)
	if apply && len(revoked) > 0 {
		if err := DB.Model(&EmptyRefund{}).Where("id IN ?", revoked).Update("status", EmptyRefundStatusRevoked).Error; err != nil {
			return err
		}
	}
	if len(added) == 0 {
		return nil
	}

	logsById := make(map[int]Log, len(logIds))
	for ids := range slices.Chunk(logIds, emptyRefundBatchSize) {
		var logs []Log
		if err := LOG_DB.Select("id", "user_id", "created_at", "request_id").Where("id IN ?", ids).Find(&logs).Error; err != nil {
			return err
		}
		for _, log := range logs {
			logsById[log.Id] = log
		}
	}
	refunded := make([]EmptyRefundLog, 0, len(logIds)) // those of all refunds, in their order
	for _, legacy := range added {
		for _, record := range legacy.Records {
			log, exists := logsById[record.LogId]
			switch {
			case exists && (log.UserId != legacy.UserId || record.OriginalLogTime > 0 && record.OriginalLogTime != log.CreatedAt),
				!exists && oldestLog > 0 && record.OriginalLogTime >= oldestLog:
				result.Foreign++
			case !exists:
				result.Cleaned++
			}
			refunded = append(refunded, EmptyRefundLog{UserId: legacy.UserId, LogKey: emptyRefundLogKey(record.LogId, log.RequestId), RequestId: log.RequestId,
				LogTime: record.OriginalLogTime, ModelName: record.ModelName, PromptTokens: record.PromptTokens, Quota: record.RefundQuota})
		}
	}

	var refunds []EmptyRefund
	var logs []EmptyRefundLog
	var err error
	if apply {
		err = DB.Transaction(func(tx *gorm.DB) error {
			// Wait for refunds of the same users on a running server. In the
			// order of the ids, as everything that locks several users.
			var userIds, locked []int
			for _, legacy := range added {
				userIds = append(userIds, legacy.UserId)
			}
			slices.Sort(userIds)
			if err := lockForUpdate(tx).Unscoped().Model(&User{}).Where("id IN ?", slices.Compact(userIds)).Order("id").Pluck("id", &locked).Error; err != nil {
				return err
			}
			var err error
			if refunds, logs, err = planLegacyEmptyRefunds(tx, added, refunded, seen); err != nil || len(refunds) == 0 {
				return err
			}
			return createLegacyEmptyRefunds(tx, refunds, logs)
		})
	} else {
		refunds, logs, err = planLegacyEmptyRefunds(DB, added, refunded, seen)
	}
	if err != nil {
		return err
	}
	result.PaidTwice += len(refunded) - len(logs)
	result.Refunds += len(refunds)
	result.Logs += len(logs)
	for _, refund := range refunds {
		result.Quota += refund.Quota
	}
	return nil
}

// planLegacyEmptyRefunds returns the refunds to store for those of the old site
// and their requests without the ones refunded before. refunded holds the
// requests of all of them in the same order; a refund without any left is not
// stored. It adds the keys to seen.
func planLegacyEmptyRefunds(db *gorm.DB, legacyRefunds []*legacyEmptyRefund, refunded []EmptyRefundLog, seen map[string]struct{}) ([]EmptyRefund, []EmptyRefundLog, error) {
	if err := markRefunded(db, refunded, seen); err != nil {
		return nil, nil, err
	}
	var refunds []EmptyRefund
	logs := make([]EmptyRefundLog, 0, len(refunded))
	for _, legacy := range legacyRefunds {
		count := len(legacy.Records)
		left := dropSeen(slices.Clone(refunded[:count]), seen)
		refunded = refunded[count:]
		if len(left) == 0 {
			continue
		}
		refund := EmptyRefund{UserId: legacy.UserId, Status: legacy.status(), CreatedAt: legacy.CreatedAt, LegacyCode: &legacy.Code, LogCount: len(left)}
		for _, log := range left {
			refund.Quota += log.Quota
		}
		refunds = append(refunds, refund)
		logs = append(logs, left...)
	}
	return refunds, logs, nil
}

// createLegacyEmptyRefunds stores refunds of the old site and their requests,
// which are in the order of the refunds.
func createLegacyEmptyRefunds(tx *gorm.DB, refunds []EmptyRefund, logs []EmptyRefundLog) error {
	if err := tx.Create(&refunds).Error; err != nil {
		return err
	}
	// The ids GORM fills in count up by one, which they do not on every MySQL
	// cluster (auto_increment_increment).
	codes := make([]string, len(refunds))
	for i, refund := range refunds {
		codes[i] = *refund.LegacyCode
	}
	var stored []EmptyRefund
	if err := tx.Select("id", "legacy_code").Where("legacy_code IN ?", codes).Find(&stored).Error; err != nil {
		return err
	}
	idByCode := make(map[string]int, len(stored))
	for _, refund := range stored {
		idByCode[*refund.LegacyCode] = refund.Id
	}
	next := 0
	for _, refund := range refunds {
		id, exists := idByCode[*refund.LegacyCode]
		if !exists {
			return gorm.ErrRecordNotFound
		}
		for range refund.LogCount {
			logs[next].RefundId = id
			next++
		}
	}
	return tx.CreateInBatches(logs, emptyRefundBatchSize).Error
}
