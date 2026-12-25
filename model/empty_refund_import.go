package model

import (
	"errors"
	"slices"
	"strconv"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"gorm.io/gorm"
)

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
// gateway's, or they were moved, and nothing is imported.
func ImportEmptyRefunds(database string, apply bool) (EmptyRefundImport, error) {
	var result EmptyRefundImport
	// The old site names a request by its log id, which ClickHouse logs lack.
	if !common.UsingMainDatabase(common.DatabaseTypeMySQL) || common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		return result, errors.New(common.LogText("the import needs the MySQL server the old refund site used, with the usage logs in it"))
	}
	if apply {
		if preview, err := ImportEmptyRefunds(database, false); err != nil || preview.Foreign > 0 {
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
	for batch := range slices.Chunk(legacyRefunds, emptyRefundBatchSize) {
		if err := importEmptyRefundBatch(batch, oldestLog, apply, &result); err != nil {
			return result, err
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
// result; without apply it only counts them.
func importEmptyRefundBatch(batch []*legacyEmptyRefund, oldestLog int64, apply bool, result *EmptyRefundImport) error {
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
	var logIds []int
	for _, legacy := range batch {
		if _, exists := importedByCode[legacy.Code]; exists {
			continue
		}
		for _, record := range legacy.Records {
			logIds = append(logIds, record.LogId)
		}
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

	for _, legacy := range batch {
		status := EmptyRefundStatusGranted
		if !legacy.Active {
			status = EmptyRefundStatusRevoked
		}
		if existing, exists := importedByCode[legacy.Code]; exists {
			result.Existing++
			if existing.Status != EmptyRefundStatusGranted || status != EmptyRefundStatusRevoked {
				continue
			}
			result.Revoked++
			if !apply {
				continue
			}
			if err := DB.Model(&EmptyRefund{}).Where("id = ?", existing.Id).Update("status", status).Error; err != nil {
				return err
			}
			continue
		}
		refunded := make([]EmptyRefundLog, 0, len(legacy.Records))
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
		var err error
		if apply {
			refunded, err = createLegacyEmptyRefund(legacy, status, refunded)
		} else {
			refunded, err = dropRefunded(DB, refunded, map[string]struct{}{})
		}
		if err != nil {
			return err
		}
		result.PaidTwice += len(legacy.Records) - len(refunded)
		if len(refunded) > 0 {
			result.Refunds++
			result.Logs += len(refunded)
			result.Quota += sumEmptyRefundQuota(refunded)
		}
	}
	return nil
}

// createLegacyEmptyRefund stores one refund of the old site with those of its
// requests that were not refunded here, and returns them.
func createLegacyEmptyRefund(legacy *legacyEmptyRefund, status string, logs []EmptyRefundLog) ([]EmptyRefundLog, error) {
	err := DB.Transaction(func(tx *gorm.DB) error {
		// Wait for a refund of the same user on a running server.
		if _, err := lockBonusAccount(tx, legacy.UserId); err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		var err error
		if logs, err = dropRefunded(tx, logs, map[string]struct{}{}); err != nil || len(logs) == 0 {
			return err
		}
		refund := EmptyRefund{UserId: legacy.UserId, Status: status, CreatedAt: legacy.CreatedAt, LegacyCode: &legacy.Code,
			LogCount: len(logs), Quota: sumEmptyRefundQuota(logs)}
		if err := tx.Create(&refund).Error; err != nil {
			return err
		}
		for i := range logs {
			logs[i].RefundId = refund.Id
		}
		return tx.CreateInBatches(logs, emptyRefundBatchSize).Error
	})
	return logs, err
}

func sumEmptyRefundQuota(logs []EmptyRefundLog) int64 {
	var quota int64
	for _, log := range logs {
		quota += log.Quota
	}
	return quota
}
