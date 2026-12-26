package service

import (
	"fmt"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/model"
	"golang.org/x/sync/singleflight"
	"gorm.io/gorm"
)

// usagePageTTL is how long the users and the flow tab of all users are answered
// from memory. New usage reaches the database every few minutes only.
const usagePageTTL = time.Minute

type usagePage struct {
	db        *gorm.DB // kept so that its address in the key stays in use
	rows      any
	expiresAt time.Time
}

var (
	usagePagesMu sync.Mutex
	usagePages   = map[string]usagePage{}
	// usagePageReads runs one read per page at a time.
	usagePageReads singleflight.Group
)

// GetUsageByUsers is model.GetQuotaDataGroupByUser, answered from memory for a
// while. The rows are shared: callers must not change them.
func GetUsageByUsers(startTime int64, endTime int64) ([]*model.QuotaData, error) {
	return readUsagePage("users", startTime, endTime, func() ([]*model.QuotaData, error) {
		return model.GetQuotaDataGroupByUser(startTime, endTime)
	})
}

// GetUsageFlow is model.GetFlowQuotaData for an administrator of role, answered
// from memory for a while. The rows are shared: callers must not change them.
func GetUsageFlow(startTime int64, endTime int64, username string, role int, upstreamDiagnostics bool) ([]*model.FlowQuotaData, error) {
	name := fmt.Sprintf("flow %q %d %t", username, role, upstreamDiagnostics)
	return readUsagePage(name, startTime, endTime, func() ([]*model.FlowQuotaData, error) {
		return model.GetFlowQuotaData(startTime, endTime, username, 0, role, upstreamDiagnostics)
	})
}

func readUsagePage[T any](name string, startTime int64, endTime int64, read func() ([]*T, error)) ([]*T, error) {
	// The usage is stored by whole hours, so periods that hold the same hours
	// have the same page: "the last 7 days" stays the same for up to an hour.
	db := model.DB
	key := fmt.Sprintf("%p %s %d %d", db, name, (startTime+3599)/3600, endTime/3600)
	usagePagesMu.Lock()
	page, ok := usagePages[key]
	usagePagesMu.Unlock()
	if ok && time.Now().Before(page.expiresAt) {
		return page.rows.([]*T), nil
	}
	rows, err, _ := usagePageReads.Do(key, func() (any, error) {
		rows, err := read()
		if err != nil {
			return nil, err
		}
		usagePagesMu.Lock()
		defer usagePagesMu.Unlock()
		for kept, page := range usagePages {
			if !time.Now().Before(page.expiresAt) {
				delete(usagePages, kept)
			}
		}
		usagePages[key] = usagePage{db: db, rows: rows, expiresAt: time.Now().Add(usagePageTTL)}
		return rows, nil
	})
	if err != nil {
		return nil, err
	}
	return rows.([]*T), nil
}
