package model

import (
	"errors"
	"slices"
	"strconv"
	"strings"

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
	table := "`" + database + "`.`refund_records`"
	const code = "COALESCE(NULLIF(redemption_code, ''), CONCAT('record-', id))"
	var groups []struct {
		Code      string
		UserId    int
		Active    int
		CreatedAt int64
	}
	if err := DB.Raw("SELECT " + code + " AS code, MIN(user_id) AS user_id, MAX(status) AS active, MIN(created_at) AS created_at FROM " + table +
		" GROUP BY " + code + " ORDER BY MIN(id)").Scan(&groups).Error; err != nil {
		return result, err
	}
	// Logs are only cleaned up by age, so a missing one newer than the oldest
	// left here has another id now, or never was this gateway's.
	var oldestLog int64
	if err := LOG_DB.Model(&Log{}).Where("type = ?", LogTypeConsume).Order("created_at").Limit(1).Select("created_at").Scan(&oldestLog).Error; err != nil {
		return result, err
	}
	for _, group := range groups {
		status := EmptyRefundStatusGranted
		if group.Active == 0 {
			status = EmptyRefundStatusRevoked
		}
		var existing EmptyRefund
		err := DB.Where("legacy_code = ?", group.Code).Take(&existing).Error
		if err == nil {
			result.Existing++
			if existing.Status == EmptyRefundStatusGranted && status == EmptyRefundStatusRevoked {
				result.Revoked++
				if apply {
					if err := DB.Model(&EmptyRefund{}).Where("id = ?", existing.Id).Update("status", status).Error; err != nil {
						return result, err
					}
				}
			}
			continue
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return result, err
		}
		filter, value := "redemption_code = ?", any(group.Code)
		if id, isRecord := strings.CutPrefix(group.Code, "record-"); isRecord {
			filter, value = "id = ?", id
		}
		var records []struct {
			LogId           int
			RefundQuota     int64
			ModelName       string
			PromptTokens    int
			OriginalLogTime int64
		}
		if err := DB.Raw("SELECT log_id, refund_quota, COALESCE(model_name, '') AS model_name, COALESCE(prompt_tokens, 0) AS prompt_tokens, COALESCE(original_log_time, 0) AS original_log_time FROM "+
			table+" WHERE "+filter+" ORDER BY id", value).Scan(&records).Error; err != nil {
			return result, err
		}
		logsById := map[int]Log{}
		for chunk := range slices.Chunk(records, emptyRefundBatchSize) {
			ids := make([]int, len(chunk))
			for i := range chunk {
				ids[i] = chunk[i].LogId
			}
			var logs []Log
			if err := LOG_DB.Select("id", "user_id", "created_at", "request_id").Where("id IN ?", ids).Find(&logs).Error; err != nil {
				return result, err
			}
			for _, log := range logs {
				logsById[log.Id] = log
			}
		}
		refunded := make([]EmptyRefundLog, 0, len(records))
		for _, record := range records {
			log, exists := logsById[record.LogId]
			switch {
			case exists && (log.UserId != group.UserId || record.OriginalLogTime > 0 && record.OriginalLogTime != log.CreatedAt),
				!exists && oldestLog > 0 && record.OriginalLogTime >= oldestLog:
				result.Foreign++
			case !exists:
				result.Cleaned++
			}
			refunded = append(refunded, EmptyRefundLog{UserId: group.UserId, LogKey: emptyRefundLogKey(record.LogId, log.RequestId), RequestId: log.RequestId,
				LogTime: record.OriginalLogTime, ModelName: record.ModelName, PromptTokens: record.PromptTokens, Quota: record.RefundQuota})
		}
		refund := EmptyRefund{UserId: group.UserId, Status: status, CreatedAt: group.CreatedAt, LegacyCode: &group.Code}
		err = DB.Transaction(func(tx *gorm.DB) error {
			// Wait for a refund of the same user on a running server.
			if _, err := lockBonusAccount(tx, group.UserId); err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			if refunded, err = dropRefunded(tx, refunded, map[string]struct{}{}); err != nil {
				return err
			}
			refund.LogCount, refund.Quota = len(refunded), 0
			for _, log := range refunded {
				refund.Quota += log.Quota
			}
			if !apply || len(refunded) == 0 {
				return nil
			}
			if err := tx.Create(&refund).Error; err != nil {
				return err
			}
			for i := range refunded {
				refunded[i].RefundId = refund.Id
			}
			return tx.CreateInBatches(refunded, emptyRefundBatchSize).Error
		})
		if err != nil {
			return result, err
		}
		result.PaidTwice += len(records) - len(refunded)
		if len(refunded) > 0 {
			result.Refunds++
			result.Logs += refund.LogCount
			result.Quota += refund.Quota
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
