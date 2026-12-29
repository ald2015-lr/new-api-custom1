package model

import (
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"gorm.io/gorm"
)

// emptyRefundImportSize is about how many requests of the old site are imported
// in one transaction. The server may be far from its database, where every
// query takes a while, so nothing is asked for one refund at a time.
const emptyRefundImportSize = 20_000

// EmptyRefundImport is what ImportEmptyRefunds did, or would do.
type EmptyRefundImport struct {
	Refunds   int   // new refunds
	Logs      int   // their requests
	Quota     int64 // their sum
	Existing  int   // refunds imported before
	Revoked   int   // of those, taken back on the old site since
	Completed int   // of those, with requests that were missing until now; Logs and Quota count them
	PaidTwice int   // requests this site had refunded already; left out
	Cleaned   int   // requests whose usage log is gone
	Foreign   int   // requests whose log id does not fit the logs here
	StartTime int64 // the new start time, 0 when it does not change
}

// EmptyRefundImportStep is a step of ImportEmptyRefunds that takes a while.
type EmptyRefundImportStep int

const (
	EmptyRefundImportReading  EmptyRefundImportStep = iota // counts requests
	EmptyRefundImportCounting                              // counts refunds
	EmptyRefundImportWriting                               // counts refunds
)

// legacyEmptyRefund is one refund of the old site: the requests one redemption
// code paid back.
type legacyEmptyRefund struct {
	ImportedId int // the refund here when it was imported before
	Code       string
	UserId     int
	Active     bool
	CreatedAt  int64
	Records    []*legacyEmptyRefundRecord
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

	// Its usage log here, nil when there is none.
	Log *legacyEmptyRefundUsage `gorm:"-"`
}

// legacyEmptyRefundUsage is what the import needs of a usage log. A whole Log
// takes ten times the memory, and there may be a million of them.
type legacyEmptyRefundUsage struct {
	UserId    int
	CreatedAt int64
	RequestId string
}

func (r *legacyEmptyRefundRecord) logKey() string {
	if r.Log == nil {
		return emptyRefundLogKey(r.LogId, "")
	}
	return emptyRefundLogKey(r.LogId, r.Log.RequestId)
}

// checkLegacyEmptyRefundDatabase: the old site is a database on the main MySQL
// server and names a request by its log id, which ClickHouse logs lack.
func checkLegacyEmptyRefundDatabase() error {
	if !common.UsingMainDatabase(common.DatabaseTypeMySQL) || common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		return errors.New(common.LogText("the import needs the MySQL server the old refund site used, with the usage logs in it"))
	}
	return nil
}

// readLegacyEmptyRefunds reads the old site's table once, by primary key, with
// the usage logs of its requests, in the order of the first record of each
// code. Asking for one code at a time goes through the whole table each time
// where the code has no usable index.
func readLegacyEmptyRefunds(database string, progress func(done, total int)) ([]*legacyEmptyRefund, error) {
	const pageSize = 4000
	table := "`" + database + "`.`refund_records`"
	var total int
	if err := DB.Raw("SELECT COUNT(*) FROM " + table).Scan(&total).Error; err != nil {
		return nil, err
	}
	var refunds []*legacyEmptyRefund
	byCode := map[string]*legacyEmptyRefund{}
	lastId, done := int64(0), 0
	for {
		var page []*legacyEmptyRefundRecord
		if err := DB.Raw("SELECT id, COALESCE(NULLIF(redemption_code, ''), CONCAT('record-', id)) AS code, user_id, COALESCE(status, 0) AS status, created_at, log_id, refund_quota, COALESCE(model_name, '') AS model_name, COALESCE(prompt_tokens, 0) AS prompt_tokens, COALESCE(original_log_time, 0) AS original_log_time FROM "+
			table+" WHERE id > ? ORDER BY id LIMIT ?", lastId, pageSize).Scan(&page).Error; err != nil {
			return nil, err
		}
		if len(page) == 0 {
			return refunds, nil
		}
		logIds := make([]int, len(page))
		for i, record := range page {
			logIds[i] = record.LogId
		}
		logsById := map[int]*legacyEmptyRefundUsage{}
		for ids := range slices.Chunk(logIds, emptyRefundBatchSize) {
			query := LOG_DB
			if common.UsingLogDatabase(common.DatabaseTypeMySQL) {
				// The id is part of each of the many indexes of the logs, and
				// MySQL needs memory for all of them (emptyRefundBatchSize).
				query = query.Table("logs USE INDEX (PRIMARY)")
			}
			var logs []Log
			if err := query.Select("id", "user_id", "created_at", "request_id").Where("id IN ?", ids).Find(&logs).Error; err != nil {
				return nil, err
			}
			for _, log := range logs {
				logsById[log.Id] = &legacyEmptyRefundUsage{UserId: log.UserId, CreatedAt: log.CreatedAt, RequestId: log.RequestId}
			}
		}
		for _, record := range page {
			refund := byCode[record.Code]
			if refund == nil {
				refund = &legacyEmptyRefund{Code: record.Code, UserId: record.UserId, CreatedAt: record.CreatedAt}
				byCode[record.Code] = refund
				refunds = append(refunds, refund)
			}
			record.Code, record.Log = refund.Code, logsById[record.LogId]
			refund.UserId = min(refund.UserId, record.UserId)
			refund.CreatedAt = min(refund.CreatedAt, record.CreatedAt)
			refund.Active = refund.Active || record.Status != 0
			refund.Records = append(refund.Records, record)
		}
		lastId = page[len(page)-1].Id
		done += len(page)
		progress(done, max(done, total))
	}
}

// ImportEmptyRefunds copies the refunds of the old refund site from its
// database on the same MySQL server, one per redemption code, so that nothing
// it refunded, or revoked, is refunded again. It moves no money: users redeem
// the codes themselves. It can run again; without apply it only counts. When a
// log id does not fit the logs here, the old site served other logs than this
// gateway's, or they were moved, and nothing is imported. It calls progress
// after every few queries.
func ImportEmptyRefunds(database string, apply bool, progress func(step EmptyRefundImportStep, done, total int)) (EmptyRefundImport, error) {
	var result EmptyRefundImport
	if err := checkLegacyEmptyRefundDatabase(); err != nil {
		return result, err
	}
	// Logs are only cleaned up by age, so a missing one newer than the oldest
	// left here has another id now, or never was this gateway's.
	var oldestLog int64
	if err := LOG_DB.Model(&Log{}).Where("type = ?", LogTypeConsume).Order("created_at").Limit(1).Select("created_at").Scan(&oldestLog).Error; err != nil {
		return result, err
	}
	legacyRefunds, err := readLegacyEmptyRefunds(database, func(done, total int) { progress(EmptyRefundImportReading, done, total) })
	if err != nil {
		return result, err
	}
	var imported []EmptyRefund
	if err := DB.Select("id", "status", "log_count", "legacy_code").Where("legacy_code IS NOT NULL").Find(&imported).Error; err != nil {
		return result, err
	}
	importedByCode := make(map[string]EmptyRefund, len(imported))
	for _, refund := range imported {
		importedByCode[*refund.LegacyCode] = refund
	}

	var added []*legacyEmptyRefund
	var revoked []int
	for _, legacy := range legacyRefunds {
		if existing, exists := importedByCode[legacy.Code]; exists {
			result.Existing++
			if existing.Status == EmptyRefundStatusGranted && !legacy.Active {
				revoked = append(revoked, existing.Id)
			}
			if len(legacy.Records) == existing.LogCount {
				continue
			}
			// This site had refunded the others first, or the old site was still
			// writing this refund when it was imported. The latter are added now:
			// they could be refunded again here. Without a usage log they cannot,
			// and were perhaps stored by a request id that is not known any more.
			legacy.ImportedId = existing.Id
			legacy.Records = slices.DeleteFunc(legacy.Records, func(record *legacyEmptyRefundRecord) bool { return record.Log == nil })
		}
		added = append(added, legacy)
		for _, record := range legacy.Records {
			switch log := record.Log; {
			case log != nil && (log.UserId != legacy.UserId || record.OriginalLogTime > 0 && record.OriginalLogTime != log.CreatedAt),
				log == nil && oldestLog > 0 && record.OriginalLogTime >= oldestLog:
				result.Foreign++
			case log == nil:
				result.Cleaned++
			}
		}
	}
	result.Revoked = len(revoked)
	if apply && result.Foreign > 0 {
		return result, nil
	}
	if apply {
		for ids := range slices.Chunk(revoked, emptyRefundBatchSize) {
			if err := DB.Model(&EmptyRefund{}).Where("id IN ?", ids).Update("status", EmptyRefundStatusRevoked).Error; err != nil {
				return result, err
			}
		}
	}
	for done := 0; done < len(added); {
		end, requests := done, 0
		for end < len(added) && (end == done || requests+len(added[end].Records) <= emptyRefundImportSize) {
			requests += len(added[end].Records)
			end++
		}
		if err := importEmptyRefundBatch(added[done:end], apply, &result); err != nil {
			return result, err
		}
		done = end
		if apply {
			progress(EmptyRefundImportWriting, done, len(added))
		} else {
			progress(EmptyRefundImportCounting, done, len(added))
		}
	}

	// Emptying the old site's database moved its start time forward: what it
	// refunded before is not known any more. Without any start time the
	// refund stays off; this one is as far back as users can search by default.
	var oldStart string
	if err := DB.Raw("SELECT v FROM `" + database + "`.`system_settings` WHERE k = 'log_start_time'").Scan(&oldStart).Error; err != nil {
		return result, err
	}
	current := operation_setting.GetEmptyRefundSetting().StartTime
	start, _ := strconv.ParseInt(oldStart, 10, 64)
	if start = max(start, current); start == 0 {
		start = common.GetTimestamp() - operation_setting.EmptyRefundDefaultDays*24*60*60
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

// importEmptyRefundBatch imports refunds of the old site and adds them to
// result; without apply it only counts them.
func importEmptyRefundBatch(batch []*legacyEmptyRefund, apply bool, result *EmptyRefundImport) error {
	var refunds []EmptyRefund
	var logs []EmptyRefundLog
	var err error
	if apply {
		// No user is locked: billing would wait for the whole batch. When a
		// running server refunds one of the requests at this moment, the unique
		// LogKey stops the import, and it can run again.
		err = DB.Transaction(func(tx *gorm.DB) error {
			var err error
			if refunds, logs, err = planLegacyEmptyRefunds(tx, batch); err != nil || len(refunds) == 0 {
				return err
			}
			return createLegacyEmptyRefunds(tx, refunds, logs)
		})
	} else {
		refunds, logs, err = planLegacyEmptyRefunds(DB, batch)
	}
	if err != nil {
		return err
	}
	for _, legacy := range batch {
		if legacy.ImportedId == 0 {
			result.PaidTwice += len(legacy.Records)
		}
	}
	for _, refund := range refunds {
		result.Logs += refund.LogCount
		result.Quota += refund.Quota
		if refund.Id > 0 {
			result.Completed++
		} else {
			result.Refunds++
			result.PaidTwice -= refund.LogCount
		}
	}
	return nil
}

// planLegacyEmptyRefunds returns the refunds to store for those of the old site
// and their requests, in the same order, without the requests refunded before.
// A refund without any left is not stored. One with an id was imported before:
// it holds only what is added to that one.
func planLegacyEmptyRefunds(db *gorm.DB, legacyRefunds []*legacyEmptyRefund) ([]EmptyRefund, []EmptyRefundLog, error) {
	var logs []EmptyRefundLog
	for i, legacy := range legacyRefunds {
		for _, record := range legacy.Records {
			log := EmptyRefundLog{RefundId: i, UserId: legacy.UserId, LogKey: record.logKey(), LogTime: record.OriginalLogTime,
				ModelName: record.ModelName, PromptTokens: record.PromptTokens, Quota: record.RefundQuota}
			if record.Log != nil {
				log.RequestId = record.Log.RequestId
			}
			logs = append(logs, log)
		}
	}
	logs, err := dropRefunded(db, logs, map[string]struct{}{})
	if err != nil {
		return nil, nil, err
	}
	var refunds []EmptyRefund
	last := -1
	for _, log := range logs {
		if log.RefundId != last { // still the place of the refund in legacyRefunds
			last = log.RefundId
			legacy := legacyRefunds[last]
			refund := EmptyRefund{Id: legacy.ImportedId, UserId: legacy.UserId, Status: EmptyRefundStatusRevoked, CreatedAt: legacy.CreatedAt, LegacyCode: &legacy.Code}
			if legacy.Active {
				refund.Status = EmptyRefundStatusGranted
			}
			refunds = append(refunds, refund)
		}
		refunds[len(refunds)-1].LogCount++
		refunds[len(refunds)-1].Quota += log.Quota
	}
	return refunds, logs, nil
}

// createLegacyEmptyRefunds stores what planLegacyEmptyRefunds returned.
func createLegacyEmptyRefunds(tx *gorm.DB, refunds []EmptyRefund, logs []EmptyRefundLog) error {
	next := 0
	for chunk := range slices.Chunk(refunds, emptyRefundBatchSize) {
		created := make([]EmptyRefund, 0, len(chunk))
		for _, refund := range chunk {
			if refund.Id == 0 {
				created = append(created, refund)
				continue
			}
			if err := tx.Model(&EmptyRefund{}).Where("id = ?", refund.Id).
				Updates(map[string]any{"log_count": gorm.Expr("log_count + ?", refund.LogCount), "quota": gorm.Expr("quota + ?", refund.Quota)}).Error; err != nil {
				return err
			}
		}
		if len(created) > 0 {
			if err := tx.Create(&created).Error; err != nil {
				return err
			}
		}
		// The ids GORM fills in count up by one, which they do not on every
		// MySQL cluster (auto_increment_increment).
		codes := make([]string, len(chunk))
		for i, refund := range chunk {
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
		for _, refund := range chunk {
			id, exists := idByCode[*refund.LegacyCode]
			if !exists {
				return gorm.ErrRecordNotFound
			}
			for range refund.LogCount {
				logs[next].RefundId = id
				next++
			}
		}
	}
	return tx.CreateInBatches(logs, emptyRefundBatchSize).Error
}

// EmptyRefundTwicePaid is what TakeBackTwicePaidEmptyRefunds takes back from
// one user.
type EmptyRefundTwicePaid struct {
	UserId    int
	Username  string
	Logs      int   // requests
	Quota     int64 // from the wallet
	CodeQuota int64 // by disabling codes of the old site nobody redeemed
}

// legacyEmptyRefundMatch is a request both sites refunded.
type legacyEmptyRefundMatch struct {
	Log  EmptyRefundLog // the refund here
	Code string         // the redemption code of the old site
}

// TakeBackTwicePaidEmptyRefunds takes back what this site refunded for requests
// the old refund site had refunded too: from the user's wallet, which may go
// below zero as in RevokeEmptyRefund. When nobody redeemed the old site's code
// yet and all its requests were refunded here, it disables the code instead.
// Those requests stay refunded, and the rest of a refund stays with the user.
// It can run again, before or after the import; without apply it changes
// nothing. It reports each user when done with them, by id.
func TakeBackTwicePaidEmptyRefunds(database string, apply bool, report func(EmptyRefundTwicePaid)) error {
	if err := checkLegacyEmptyRefundDatabase(); err != nil {
		return err
	}
	var matches []legacyEmptyRefundMatch
	for lastId := 0; ; {
		var logs []EmptyRefundLog
		if err := paidEmptyRefundLogs(DB).Where("id > ?", lastId).Order("id").Limit(emptyRefundBatchSize).Find(&logs).Error; err != nil {
			return err
		}
		if len(logs) == 0 {
			break
		}
		lastId = logs[len(logs)-1].Id
		found, err := matchLegacyEmptyRefunds(database, logs)
		if err != nil {
			return err
		}
		matches = append(matches, found...)
	}
	byCode := map[string][]EmptyRefundLog{}
	for _, match := range matches {
		byCode[match.Code] = append(byCode[match.Code], match.Log)
	}
	fromWallet := map[int][]EmptyRefundLog{}
	unusedCodes := map[int][]Redemption{}
	for codes := range slices.Chunk(slices.Collect(maps.Keys(byCode)), emptyRefundBatchSize) {
		var redemptions []Redemption
		if err := DB.Unscoped().Where(commonKeyCol+" IN ? AND status <> ?", codes, common.RedemptionCodeStatusUsed).Find(&redemptions).Error; err != nil {
			return err
		}
		var usable []string
		notRedeemed := map[string]Redemption{}
		for _, code := range redemptions {
			notRedeemed[code.Key] = code
			if isUsableRedemption(&code) {
				usable = append(usable, code.Key)
			}
		}
		var requests []struct {
			Code  string
			Count int
		}
		if len(usable) > 0 {
			if err := DB.Raw("SELECT redemption_code AS code, COUNT(*) AS count FROM `"+database+"`.`refund_records` WHERE redemption_code IN ? GROUP BY redemption_code", usable).Scan(&requests).Error; err != nil {
				return err
			}
		}
		requestsByCode := make(map[string]int, len(requests))
		for _, request := range requests {
			requestsByCode[request.Code] = request.Count
		}
		for _, code := range codes {
			logs, userId := byCode[code], byCode[code][0].UserId
			redemption, open := notRedeemed[code]
			if open && !isUsableRedemption(&redemption) {
				continue // nobody got its money, and nobody can any more
			}
			if open && requestsByCode[code] == len(logs) {
				unusedCodes[userId] = append(unusedCodes[userId], redemption)
			} else {
				fromWallet[userId] = append(fromWallet[userId], logs...)
			}
		}
	}

	userIds := slices.Concat(slices.Collect(maps.Keys(fromWallet)), slices.Collect(maps.Keys(unusedCodes)))
	slices.Sort(userIds)
	userIds = slices.Compact(userIds)
	names, err := usernamesByIds(userIds)
	if err != nil {
		return err
	}
	for _, id := range userIds {
		taken := EmptyRefundTwicePaid{UserId: id, Username: names[id]}
		logs := fromWallet[id]
		for _, code := range unusedCodes[id] {
			if apply {
				result := DB.Model(&Redemption{}).Where("id = ? AND status = ?", code.Id, common.RedemptionCodeStatusEnabled).Update("status", common.RedemptionCodeStatusDisabled)
				if result.Error != nil {
					return result.Error
				}
				if result.RowsAffected != 1 {
					var status int
					if err := DB.Unscoped().Model(&Redemption{}).Where("id = ?", code.Id).Select("status").Scan(&status).Error; err != nil {
						return err
					}
					if status == common.RedemptionCodeStatusUsed { // redeemed since
						logs = append(logs, byCode[code.Key]...)
					}
					continue // or disabled since, by another run of this command too
				}
			}
			taken.Logs += len(byCode[code.Key])
			taken.CodeQuota += int64(code.Quota)
		}
		if apply && len(logs) > 0 {
			if logs, err = takeBackEmptyRefundLogs(id, logs); err != nil {
				return err
			}
		}
		taken.Logs += len(logs)
		taken.Quota = sumEmptyRefundQuota(logs)
		if taken.Logs > 0 {
			report(taken)
		}
	}
	return nil
}

func isUsableRedemption(code *Redemption) bool {
	return !code.DeletedAt.Valid && code.Status == common.RedemptionCodeStatusEnabled && (code.ExpiredTime == 0 || code.ExpiredTime >= common.GetTimestamp())
}

func sumEmptyRefundQuota(logs []EmptyRefundLog) int64 {
	var quota int64
	for _, log := range logs {
		quota += log.Quota
	}
	return quota
}

// paidEmptyRefundLogs are the requests refunded to the balance here and not
// taken back.
func paidEmptyRefundLogs(db *gorm.DB) *gorm.DB {
	return db.Where("quota > 0 AND refund_id IN (?)", DB.Model(&EmptyRefund{}).Select("id").Where("legacy_code IS NULL AND status = ?", EmptyRefundStatusGranted))
}

// matchLegacyEmptyRefunds returns those of the requests the old site refunded
// too and did not take back.
func matchLegacyEmptyRefunds(database string, logs []EmptyRefundLog) ([]legacyEmptyRefundMatch, error) {
	var requestIds []string
	byRequestId, byLogId := map[string]EmptyRefundLog{}, map[int]EmptyRefundLog{}
	for _, log := range logs {
		if id, old := strings.CutPrefix(log.LogKey, "id:"); old {
			logId, _ := strconv.Atoi(id)
			byLogId[logId] = log
			continue
		}
		requestIds = append(requestIds, log.RequestId)
		byRequestId[log.RequestId] = log
	}
	if len(requestIds) > 0 {
		var usage []Log
		if err := LOG_DB.Select("id", "request_id").Where("request_id IN ? AND type = ?", requestIds, LogTypeConsume).Find(&usage).Error; err != nil {
			return nil, err
		}
		for _, log := range usage {
			byLogId[log.Id] = byRequestId[log.RequestId]
		}
	}
	if len(byLogId) == 0 {
		return nil, nil
	}
	var records []legacyEmptyRefundRecord
	if err := DB.Raw("SELECT log_id, user_id, COALESCE(original_log_time, 0) AS original_log_time, COALESCE(NULLIF(redemption_code, ''), CONCAT('record-', id)) AS code FROM `"+database+"`.`refund_records` WHERE log_id IN ? AND status <> 0",
		slices.Collect(maps.Keys(byLogId))).Scan(&records).Error; err != nil {
		return nil, err
	}
	var matches []legacyEmptyRefundMatch
	matched := map[int]bool{}
	for _, record := range records {
		log := byLogId[record.LogId]
		// Another user or time: the old site served other logs than this
		// gateway's.
		if record.UserId != log.UserId || record.OriginalLogTime != 0 && record.OriginalLogTime != log.LogTime || matched[log.Id] {
			continue
		}
		matched[log.Id] = true // once, also when the usage log was copied
		matches = append(matches, legacyEmptyRefundMatch{Log: log, Code: record.Code})
	}
	return matches, nil
}

// takeBackEmptyRefundLogs takes back what the user got here for those requests
// and returns the ones it took back.
func takeBackEmptyRefundLogs(userId int, logs []EmptyRefundLog) ([]EmptyRefundLog, error) {
	ids := make([]int, len(logs))
	for i, log := range logs {
		ids[i] = log.Id
	}
	var taken []EmptyRefundLog
	var quota int64 // their sum
	err := DB.Transaction(func(tx *gorm.DB) error {
		// First: no plain SELECT may run before this lock (bonus.go).
		if _, err := lockBonusAccount(tx, userId); err != nil {
			return err
		}
		byRefund := map[int]int64{}
		for chunk := range slices.Chunk(ids, emptyRefundBatchSize) {
			// An administrator may have taken a refund back since.
			var paid []EmptyRefundLog
			if err := paidEmptyRefundLogs(tx).Where("id IN ?", chunk).Find(&paid).Error; err != nil {
				return err
			}
			paidIds := make([]int, len(paid))
			for i, log := range paid {
				paidIds[i] = log.Id
				byRefund[log.RefundId] += log.Quota
			}
			if err := tx.Model(&EmptyRefundLog{}).Where("id IN ?", paidIds).Update("quota", 0).Error; err != nil {
				return err
			}
			taken = append(taken, paid...)
		}
		if len(taken) == 0 {
			return nil
		}
		quota = sumEmptyRefundQuota(taken)
		refundIds := slices.Sorted(maps.Keys(byRefund))
		for _, id := range refundIds {
			if err := tx.Model(&EmptyRefund{}).Where("id = ?", id).Update("quota", gorm.Expr("quota - ?", byRefund[id])).Error; err != nil {
				return err
			}
		}
		if err := tx.Model(&EmptyRefund{}).Where("id IN ? AND quota = 0", refundIds).
			Updates(map[string]any{"status": EmptyRefundStatusRevoked, "revoked_at": common.GetTimestamp()}).Error; err != nil {
			return err
		}
		return addRefundQuotaTx(tx, userId, -quota, -quota)
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil // the user is gone
	}
	if err != nil || len(taken) == 0 {
		return nil, err
	}
	if err := cacheIncrUserQuota(userId, -quota); err != nil {
		common.SysError(common.LogText("failed to sync the empty response refund of user %d to the quota cache: %s", userId, err.Error()))
	}
	RecordLog(userId, LogTypeRefund, common.NewMessage("Took back {{quota}} that was refunded twice: {{count}} requests had been refunded on the old refund site before",
		map[string]any{"quota": logger.FormatQuota(int(quota)), "count": len(taken)}))
	return taken, nil
}
