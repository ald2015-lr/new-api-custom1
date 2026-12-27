package model

import (
	"context"
	"slices"
	"time"

	"github.com/QuantumNous/new-api/common"

	"golang.org/x/sync/errgroup"
	"gorm.io/gorm"
)

// userIpsListed is how many addresses or users a report lists at most. Tests
// lower it.
var userIpsListed = 500

// IpUsage is what requests add up to within the period of a report. FirstAt is
// the first use on record, also before the period: an address is not new because
// the report looks back only a few days.
type IpUsage struct {
	Requests int64 `json:"requests"`
	Errors   int64 `json:"errors"`
	Quota    int64 `json:"quota"`
	FirstAt  int64 `json:"first_at"`
	LastAt   int64 `json:"last_at"`
}

// IpTokenUsage is what an API key was used for from an address.
type IpTokenUsage struct {
	Id      int    `json:"id" gorm:"column:token_id"` // 0 is the playground
	Name    string `json:"name" gorm:"-"`
	Deleted bool   `json:"deleted" gorm:"-"`
	IpUsage
}

// UserIp is an address in the report about a user.
type UserIp struct {
	Ip string `json:"ip"`
	IpUsage
	UserAgent string `json:"user_agent" gorm:"-"`
	// OtherUsers is how many other users used the address within the period.
	OtherUsers int            `json:"other_users" gorm:"-"`
	Tokens     []IpTokenUsage `json:"tokens" gorm:"-"`
}

// UserIpReport tells from which addresses a user called the API.
type UserIpReport struct {
	Enabled bool `json:"enabled"`
	Days    int  `json:"days"`
	// RecordedSince is the first use on record of any user, 0 without any. The
	// recording can have begun in the middle of a day.
	RecordedSince int64 `json:"recorded_since"`
	// FirstAt is the first use on record of this user.
	FirstAt int64 `json:"first_at"`
	Totals  struct {
		Ips      int64 `json:"ips"`
		Requests int64 `json:"requests"`
		Errors   int64 `json:"errors"`
		Quota    int64 `json:"quota"`
	} `json:"totals"`
	Ips []*UserIp `json:"ips"`
	// Others is what came from addresses that were too many to keep each.
	Others    *IpUsage `json:"others"`
	Truncated bool     `json:"truncated"`
}

// IpUser is a user in the report about an address.
type IpUser struct {
	UserId   int    `json:"user_id"`
	Username string `json:"username" gorm:"-"`
	IpUsage
	UserAgent string `json:"user_agent" gorm:"-"`
}

// IpUserReport tells who called the API from an address, whoever used it last
// first.
type IpUserReport struct {
	Ip            string    `json:"ip"`
	Days          int       `json:"days"`
	RecordedSince int64     `json:"recorded_since"`
	Users         []*IpUser `json:"users"`
	Truncated     bool      `json:"truncated"`
}

// userIpReader reads the table for one report, which ends after
// quotaDataTimeout.
type userIpReader struct {
	ctx   context.Context
	start int64 // the first day of the period
}

func newUserIpReader(ctx context.Context, days int) (userIpReader, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(ctx, quotaDataTimeout+time.Second)
	return userIpReader{ctx: ctx, start: oldestUserIpDay(days)}, cancel
}

// table returns a query of columns. The number of values in its conditions
// changes all the time, so it goes out unprepared: a prepared statement of each
// would stay on every connection.
func (r userIpReader) table(columns string, args ...any) *gorm.DB {
	db := unprepared(r.ctx).Model(&UserIpUsage{})
	return db.Select(quotaDataColumns(db, columns, ""), args...)
}

// usageInPeriod selects the columns of IpUsage, with ?: the period three times.
// The rows are those of all days.
const usageInPeriod = "SUM(CASE WHEN day >= ? THEN requests ELSE 0 END) AS requests, SUM(CASE WHEN day >= ? THEN errors ELSE 0 END) AS errors, SUM(CASE WHEN day >= ? THEN quota ELSE 0 END) AS quota, MIN(first_at) AS first_at, MAX(last_at) AS last_at"

// UserIpOrder is what comes first in a report. The names are those of
// usageInPeriod, not the columns.
type UserIpOrder string

const (
	// UserIpsBySpending finds a thief among the many addresses of a phone, also
	// when he is gone for days.
	UserIpsBySpending UserIpOrder = "quota DESC, last_at DESC"
	UserIpsByLastUse  UserIpOrder = "last_at DESC"
)

// grouped returns the usage of each value of columns, of which something was in
// the period.
func (r userIpReader) grouped(order UserIpOrder, columns string, condition string, args ...any) *gorm.DB {
	return r.table(columns+", "+usageInPeriod, r.start, r.start, r.start).
		Where(condition, args...).
		Group(columns).Having("MAX(day) >= ?", r.start).
		Order(string(order) + ", " + columns)
}

func (r userIpReader) recordedSince(since *int64) error {
	first := unprepared(r.ctx).Model(&UserIpUsage{}).Select("MIN(day)")
	return r.table("COALESCE(MIN(first_at), 0)").Where("day = (?)", first).Scan(since).Error
}

// agents calls found with the user agent of each last use in lastAt.
func (r userIpReader) agents(lastAt []int64, found func(row UserIpUsage), condition string, args ...any) error {
	var rows []UserIpUsage
	err := r.table("user_id, ip, last_at, user_agent").Where("day >= ?", r.start).Where(condition, args...).Where("last_at IN ?", lastAt).Find(&rows).Error
	for _, row := range rows {
		found(row)
	}
	return err
}

// GetUserIps returns the report about a user for the last days, with the
// addresses and the keys of each in order.
func GetUserIps(ctx context.Context, userId int, days int, order UserIpOrder) (*UserIpReport, error) {
	r, cancel := newUserIpReader(ctx, days)
	defer cancel()
	report := &UserIpReport{Enabled: common.UserIpRecordEnabled, Days: days, Ips: []*UserIp{}}
	var sums struct {
		Ips int64
		IpUsage
		OtherRequests, OtherErrors, OtherQuota, OtherFirstAt, OtherLastAt int64
	}
	// The database may be far away, so what does not wait for each other goes
	// out together.
	var group errgroup.Group
	group.Go(func() error { return r.recordedSince(&report.RecordedSince) })
	group.Go(func() error {
		const other = "CASE WHEN day >= ? AND ip = '' THEN "
		return r.table("COUNT(DISTINCT CASE WHEN day >= ? AND ip <> '' THEN ip END) AS ips, "+usageInPeriod+
			", SUM("+other+"requests ELSE 0 END) AS other_requests, SUM("+other+"errors ELSE 0 END) AS other_errors, SUM("+other+"quota ELSE 0 END) AS other_quota, MIN("+other+"first_at END) AS other_first_at, MAX("+other+"last_at END) AS other_last_at",
			r.start, r.start, r.start, r.start, r.start, r.start, r.start, r.start, r.start).
			Where("user_id = ?", userId).Having("COUNT(*) > 0").Scan(&sums).Error
	})
	group.Go(func() error {
		return r.grouped(order, "ip", "user_id = ? AND ip <> ''", userId).Limit(userIpsListed + 1).Find(&report.Ips).Error
	})
	if err := group.Wait(); err != nil {
		return nil, quotaDataError(err)
	}
	report.FirstAt = sums.FirstAt
	report.Totals.Ips, report.Totals.Requests, report.Totals.Errors, report.Totals.Quota = sums.Ips, sums.Requests, sums.Errors, sums.Quota
	if sums.OtherLastAt > 0 {
		report.Others = &IpUsage{sums.OtherRequests, sums.OtherErrors, sums.OtherQuota, sums.OtherFirstAt, sums.OtherLastAt}
	}
	if len(report.Ips) > userIpsListed {
		report.Ips, report.Truncated = report.Ips[:userIpsListed], true
	}
	if len(report.Ips) == 0 {
		return report, nil
	}

	byIp, ips, lastAt := map[string]*UserIp{}, make([]string, 0, len(report.Ips)), make([]int64, 0, len(report.Ips))
	for _, ip := range report.Ips {
		ip.Tokens = []IpTokenUsage{}
		byIp[ip.Ip], ips, lastAt = ip, append(ips, ip.Ip), append(lastAt, ip.LastAt)
	}
	group = errgroup.Group{}
	group.Go(func() error {
		return r.agents(lastAt, func(row UserIpUsage) {
			if ip := byIp[row.Ip]; ip != nil && ip.LastAt == row.LastAt {
				ip.UserAgent = row.UserAgent
			}
		}, "user_id = ?", userId)
	})
	group.Go(func() error {
		var others []struct {
			Ip    string
			Users int
		}
		// MySQL finds the users of an address in the index without reading each
		// of their days. With COUNT(DISTINCT user_id) it reads them all, which
		// are very many when a proxy does not pass on the addresses of the users.
		users := unprepared(r.ctx).Model(&UserIpUsage{}).Select("ip, user_id").Where("ip IN ? AND user_id <> ?", ips, userId).
			Group("ip, user_id").Having("MAX(day) >= ?", r.start)
		db := unprepared(r.ctx)
		err := db.Table("(?) AS used", users).Select(quotaDataColumns(db, "ip, COUNT(*) AS users", "")).Group("ip").Find(&others).Error
		for _, other := range others {
			byIp[other.Ip].OtherUsers = other.Users
		}
		return err
	})
	group.Go(func() error {
		var tokens []struct {
			Ip string
			IpTokenUsage
		}
		err := r.grouped(order, "ip, token_id", "user_id = ? AND ip IN ?", userId, ips).Find(&tokens).Error
		if err != nil {
			return err
		}
		ids := make([]int, 0, len(tokens))
		for _, token := range tokens {
			ids = append(ids, token.Id)
		}
		names, err := r.tokenNames(ids)
		for _, token := range tokens {
			stored, found := names[token.Id]
			token.Name, token.Deleted = stored.Name, token.Id != 0 && (!found || stored.DeletedAt.Valid)
			byIp[token.Ip].Tokens = append(byIp[token.Ip].Tokens, token.IpTokenUsage)
		}
		return err
	})
	return report, quotaDataError(group.Wait())
}

// tokenNames returns the names of API keys, deleted ones included.
func (r userIpReader) tokenNames(ids []int) (map[int]Token, error) {
	slices.Sort(ids)
	names := map[int]Token{}
	for ids := range slices.Chunk(slices.Compact(ids), 1000) {
		var tokens []Token
		if err := unprepared(r.ctx).Unscoped().Select("id", "name", "deleted_at").Where("id IN ?", ids).Find(&tokens).Error; err != nil {
			return nil, err
		}
		for _, token := range tokens {
			names[token.Id] = token
		}
	}
	return names, nil
}

// GetIpUsers returns the report about an address in the form of IPNetwork for
// the last days.
func GetIpUsers(ctx context.Context, ip string, days int) (*IpUserReport, error) {
	r, cancel := newUserIpReader(ctx, days)
	defer cancel()
	report := &IpUserReport{Ip: ip, Days: days, Users: []*IpUser{}}
	var group errgroup.Group
	group.Go(func() error { return r.recordedSince(&report.RecordedSince) })
	var ids []int
	group.Go(func() error {
		// The index knows these without the rows, which may be very many, for
		// example when a proxy does not pass on the addresses of the users.
		return r.table("user_id").Where("ip = ? AND day >= ?", ip, r.start).
			Group("user_id").Order("MAX(day) DESC, user_id").Limit(userIpsListed+1).Pluck("user_id", &ids).Error
	})
	if err := group.Wait(); err != nil {
		return nil, quotaDataError(err)
	}
	if len(ids) > userIpsListed {
		ids, report.Truncated = ids[:userIpsListed], true
	}
	if len(ids) == 0 {
		return report, nil
	}
	if err := r.grouped(UserIpsByLastUse, "user_id", "ip = ? AND user_id IN ?", ip, ids).Find(&report.Users).Error; err != nil {
		return nil, quotaDataError(err)
	}
	byId, lastAt := map[int]*IpUser{}, make([]int64, 0, len(report.Users))
	for _, user := range report.Users {
		byId[user.UserId], lastAt = user, append(lastAt, user.LastAt)
	}
	group = errgroup.Group{}
	group.Go(func() error {
		return r.agents(lastAt, func(row UserIpUsage) {
			if user := byId[row.UserId]; user != nil && user.LastAt == row.LastAt {
				user.UserAgent = row.UserAgent
			}
		}, "ip = ? AND user_id IN ?", ip, ids)
	})
	group.Go(func() error {
		var users []User
		err := unprepared(r.ctx).Unscoped().Select("id", "username").Where("id IN ?", ids).Find(&users).Error
		for _, user := range users {
			byId[user.Id].Username = user.Username
		}
		return err
	})
	return report, quotaDataError(group.Wait())
}
