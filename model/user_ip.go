package model

import (
	"cmp"
	"context"
	"errors"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

// The addresses from which users call the API, for root to see whether somebody
// else uses a stolen key. The usage logs have the address of each request
// (logAddress); UserIpUsage adds them up by day, so that a page about one user or
// one address reads a few rows and not the logs. Nobody but root gets to see
// either, except for the logs of a user who switched the recording on himself.

// UserIpUsage is what one user did on one Beijing day with one API key from one
// address. IPv6 addresses are recorded by their /64 (IPNetwork). Token 0 is the
// playground.
//
// The row with the empty address and token 0 has the rest of the day, when a
// user's addresses were too many to keep each (userIpsPerDay).
type UserIpUsage struct {
	UserId    int    `gorm:"primaryKey;autoIncrement:false;index:idx_user_ip_usages_ip,priority:2"`
	Day       int64  `gorm:"primaryKey;autoIncrement:false;index:idx_user_ip_usages_ip,priority:3;index:idx_user_ip_usages_day"` // when it began
	TokenId   int    `gorm:"primaryKey;autoIncrement:false"`
	Ip        string `gorm:"primaryKey;type:varchar(45);index:idx_user_ip_usages_ip,priority:1"`
	Requests  int64  `gorm:"not null"`
	Errors    int64  `gorm:"not null"`
	Quota     int64  `gorm:"not null"`
	FirstAt   int64  `gorm:"not null"`
	LastAt    int64  `gorm:"not null"`
	UserAgent string `gorm:"type:varchar(120);not null"` // of the last request
}

const (
	userIpSaveInterval = 10 * time.Second
	userAgentLength    = 120
)

// Variables for the tests only.
var (
	// userIpsPerDay is how many addresses, with the keys that used them, a
	// server keeps of one user and day. Somebody who sends each request from
	// another address must not fill the table.
	userIpsPerDay = 300
	// userIpsInMemory is how many it keeps of all users and day. The rows of the
	// rest, one per user, may be as many again.
	userIpsInMemory = 100_000
	// userIpBatch is how many rows one statement adds or deletes.
	userIpBatch = 200
	// siteIpsAtOnce is how many logs one statement of ClearSiteIps looks at.
	siteIpsAtOnce = 5000
)

// RequestIP is the address to record for a request, in its usual notation: that
// of c.ClientIP, or when this one is Cloudflare's, the address of the visitor as
// Cloudflare tells it. A site behind Cloudflare and nginx would otherwise record
// Cloudflare's address for everybody.
//
// Whoever does not come through Cloudflare cannot choose it with that header.
func RequestIP(c *gin.Context) string {
	if ip, ok := common.GetContextKeyType[string](c, constant.ContextKeyRequestIP); ok {
		return ip
	}
	ip := ""
	if peer, err := netip.ParseAddr(c.ClientIP()); err == nil {
		ip = peer.Unmap().String()
		if told := c.Request.Header.Values("CF-Connecting-IP"); len(told) == 1 && common.IsCloudflareIP(peer) {
			if visitor, err := netip.ParseAddr(told[0]); err == nil && visitor.Zone() == "" {
				ip = visitor.Unmap().String()
			}
		}
	}
	common.SetContextKey(c, constant.ContextKeyRequestIP, ip)
	return ip
}

// IPNetwork returns the form in which UserIpUsage has an address: IPv4 as it is,
// IPv6 as its /64, for a customer usually has a whole one and his devices change
// their address in it every day. It takes such a /64 too, and returns "" for
// what is no address.
func IPNetwork(ip string) string {
	ip, bits, isPrefix := strings.Cut(strings.TrimSpace(ip), "/")
	addr, err := netip.ParseAddr(ip)
	if err != nil || addr.Zone() != "" {
		return ""
	}
	if addr = addr.Unmap(); addr.Is4() && !isPrefix {
		return addr.String()
	}
	if addr.Is4() || isPrefix && bits != "64" {
		return ""
	}
	network, _ := addr.Prefix(64)
	return network.String()
}

// networkPatterns returns what LIKE finds the addresses of an IPv6 network in the
// usage logs with, each with what they must not be like. It returns nothing when
// network is not in the form of IPNetwork.
//
// "::" stands for the longest run of zeros in an address. When it is one that the
// network begins with, the text does not tell where the run ends, but the number
// of groups after it does.
func networkPatterns(network string) (patterns [][2]string) {
	prefix, err := netip.ParsePrefix(network)
	if err != nil || prefix.Bits() != 64 || !prefix.Addr().Is6() {
		return nil
	}
	address := prefix.Addr().As16()
	groups := make([]string, 4)
	for i := range groups {
		groups[i] = strconv.FormatUint(uint64(address[2*i])<<8|uint64(address[2*i+1]), 16)
	}
	full := strings.Join(groups, ":") + ":"
	patterns = [][2]string{{full + "%", full + "%:%:%:%:%"}}
	for begin := 0; begin < len(groups); begin++ {
		end := begin
		for end < len(groups) && groups[end] == "0" {
			end++
		}
		text := strings.Join(groups[:begin], ":") + "::"
		switch {
		case end == begin:
			continue
		case end == len(groups): // the zeros may go on
			patterns = append(patterns, [2]string{text + "%", text + "%:%:%:%:%"})
		case end-begin > 1: // a single one is written as it is
			text += strings.Join(groups[end:], ":") + ":%:%:%:%"
			patterns = append(patterns, [2]string{text, text + ":%"})
		}
		begin = end
	}
	return patterns
}

// logAddress returns the address for a usage log of a request, and the other
// column of the log. An address that the user did not ask to record is marked
// there as one for root only, and a log whose request is recorded as one with a
// detailed log.
func logAddress(c *gin.Context, userId int, other *LogOther) (ip string, encodedOther string) {
	if _, recorded := common.GetContextKey(c, constant.ContextKeyRequestDetail); recorded {
		if other == nil {
			other = NewLogOther()
		}
		other.SetRoot(logOtherRequestDetailKey, true)
	}
	settings, err := GetUserSetting(userId, false)
	chosen := err == nil && settings.RecordIpLog
	if chosen || common.UserIpRecordEnabled {
		ip = RequestIP(c)
	}
	if chosen || ip == "" {
		return ip, other.JSONString()
	}
	if other == nil {
		other = NewLogOther()
	}
	other.SetRoot(logOtherSiteIpKey, true)
	if encodedOther = other.JSONString(); encodedOther == "" {
		return "", "" // without the mark the user would see it
	}
	return ip, encodedOther
}

// ApiCall is a request with an API key or from the playground whose address is
// recorded.
type ApiCall struct {
	user    userIpKey // without the day
	agent   string
	charged atomic.Bool
}

// BeginApiCall notes who calls and from where. It returns nil when addresses are
// not recorded.
func BeginApiCall(c *gin.Context) *ApiCall {
	if !common.UserIpRecordEnabled {
		return nil
	}
	call := &ApiCall{
		user:  userIpKey{userId: c.GetInt("id"), tokenId: c.GetInt("token_id"), ip: IPNetwork(RequestIP(c))},
		agent: c.Request.UserAgent(),
	}
	if call.user.ip == "" || call.user.userId <= 0 {
		return nil
	}
	common.SetContextKey(c, constant.ContextKeyApiCall, call)
	return call
}

// charge adds what the request cost, whether or not consume logs are kept.
func (call *ApiCall) charge(quota int) {
	call.charged.Store(true)
	userIps.add(call.user, userIpCount{quota: int64(quota), agent: call.agent})
}

// End counts the request. usesModel is false for one that only read something,
// such as the list of models: it shows that the key was used from this address,
// but it is no request to a model.
func (call *ApiCall) End(usesModel bool, failed bool) {
	count := userIpCount{agent: call.agent}
	if usesModel || call.charged.Load() {
		count.requests = 1
		if failed {
			count.errors = 1
		}
	}
	userIps.add(call.user, count)
}

type userIpKey struct {
	userId, tokenId int
	day             int64
	ip              string
}

type userIpCount struct {
	requests, errors, quota int64
	firstAt, lastAt         int64
	agent                   string
}

// userIpEntry is what this server counted for one row of UserIpUsage since it
// last wrote it. It stays when there is nothing to write any more: that the
// address is known does not have to be found out again.
type userIpEntry struct {
	key userIpKey
	userIpCount
	unsaved bool // it stands in userIpCounter.unsaved
}

type userIpDay struct {
	userId int
	day    int64
}

// userIpCounter adds up in memory what SaveUserIps writes.
type userIpCounter struct {
	saving sync.Mutex // the last save of a server that stops waits for one that had begun

	sync.Mutex // guards the rest
	entries    map[userIpKey]*userIpEntry
	ofUser     map[userIpDay]int // how many addresses with a row of their own
	day        int64             // that of the latest request
	unsaved    []*userIpEntry
	writing    int   // how many rows a save has taken and not written yet
	dropped    int64 // requests there was no room for
}

func newUserIpCounter() *userIpCounter {
	return &userIpCounter{entries: map[userIpKey]*userIpEntry{}, ofUser: map[userIpDay]int{}}
}

var userIps = newUserIpCounter()

// add counts something that happened now.
func (u *userIpCounter) add(key userIpKey, count userIpCount) {
	u.Lock()
	defer u.Unlock()
	u.addAtLocked(common.GetTimestamp(), key, count)
}

func (u *userIpCounter) addAtLocked(now int64, key userIpKey, count userIpCount) {
	key.day = BeijingDayStart(now)
	if key.day != u.day {
		// It may also be an earlier one, once a clock that was wrong is right again.
		u.beginDayLocked(key.day)
	}
	count.firstAt, count.lastAt = now, now
	u.addLocked(key, count)
}

func (u *userIpCounter) addLocked(key userIpKey, count userIpCount) {
	entry := u.entries[key]
	if entry == nil {
		own := userIpDay{key.userId, key.day}
		if key.ip != "" && (u.ofUser[own] >= userIpsPerDay || len(u.entries) >= userIpsInMemory) {
			key.ip, key.tokenId = "", 0
			entry = u.entries[key]
		}
		if entry == nil {
			if len(u.entries) >= 2*userIpsInMemory {
				u.dropped += count.requests
				return
			}
			entry = &userIpEntry{key: key}
			u.entries[key] = entry
			if key.ip != "" {
				u.ofUser[own]++
			}
		}
	}
	entry.requests += count.requests
	entry.errors += count.errors
	entry.quota += count.quota
	if entry.firstAt == 0 || count.firstAt < entry.firstAt {
		entry.firstAt = count.firstAt
	}
	if count.lastAt >= entry.lastAt {
		entry.lastAt, entry.agent = count.lastAt, count.agent
		if len(entry.agent) > 4*userAgentLength {
			// Not to keep a header of a megabyte.
			entry.agent = strings.Clone(entry.agent[:4*userAgentLength])
		}
	}
	if !entry.unsaved {
		entry.unsaved = true
		u.unsaved = append(u.unsaved, entry)
	}
}

// beginDayLocked forgets the addresses of all other days, except for what is still
// to be written.
func (u *userIpCounter) beginDayLocked(day int64) {
	u.day = day
	for key, entry := range u.entries {
		if key.day != day && !entry.unsaved {
			delete(u.entries, key)
		}
	}
	for own := range u.ofUser {
		if own.day != day {
			delete(u.ofUser, own)
		}
	}
}

// take returns the rows to write, in the order of the primary key: two servers
// that write the same rows then wait for each other instead of ending in a
// deadlock.
func (u *userIpCounter) take() (rows []UserIpUsage) {
	u.Lock()
	unsaved := u.unsaved
	u.unsaved = nil
	rows = make([]UserIpUsage, 0, len(unsaved))
	for _, entry := range unsaved {
		rows = append(rows, UserIpUsage{
			UserId: entry.key.userId, Day: entry.key.day, TokenId: entry.key.tokenId, Ip: entry.key.ip,
			Requests: entry.requests, Errors: entry.errors, Quota: entry.quota,
			FirstAt: entry.firstAt, LastAt: entry.lastAt, UserAgent: entry.agent,
		})
		entry.userIpCount, entry.unsaved = userIpCount{}, false
	}
	u.writing = len(rows)
	dropped := u.dropped
	u.dropped = 0
	u.Unlock()
	if dropped > 0 {
		common.SysError(common.LogText("IP addresses of API calls: no room for %d requests, they are not counted", dropped))
	}
	for i := range rows {
		rows[i].UserAgent = cleanUserAgent(rows[i].UserAgent)
	}
	slices.SortFunc(rows, func(a, b UserIpUsage) int {
		return cmp.Or(cmp.Compare(a.UserId, b.UserId), cmp.Compare(a.Day, b.Day), cmp.Compare(a.TokenId, b.TokenId), cmp.Compare(a.Ip, b.Ip))
	})
	return rows
}

// written ends the save of rows that take returned.
func (u *userIpCounter) written(rows []UserIpUsage) {
	u.Lock()
	defer u.Unlock()
	u.writing -= len(rows)
}

// putBack keeps rows that take returned and that were not written for the next
// time.
func (u *userIpCounter) putBack(rows []UserIpUsage) {
	u.Lock()
	defer u.Unlock()
	u.writing -= len(rows)
	for _, row := range rows {
		u.addLocked(userIpKey{row.UserId, row.TokenId, row.Day, row.Ip}, userIpCount{row.Requests, row.Errors, row.Quota, row.FirstAt, row.LastAt, row.UserAgent})
	}
}

// cleanUserAgent keeps the printable ASCII characters: a client may send
// anything, and a character that the table cannot take would keep the rows
// written with it out as well, for ever.
func cleanUserAgent(agent string) string {
	agent = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < ' ' || r > '~' {
			return -1
		}
		return r
	}, agent))
	return agent[:min(len(agent), userAgentLength)]
}

// SaveUserIps adds what this server counted to the table.
func SaveUserIps() { userIps.save() }

// save adds what was counted to the table. A server without the table, or
// without the database, tries again the next time.
func (u *userIpCounter) save() {
	u.saving.Lock()
	defer u.saving.Unlock()
	rows := u.take()
	kept := 0
	var failure error
	for len(rows) > 0 {
		batch := rows[:min(userIpBatch, len(rows))]
		rows = rows[len(batch):]
		err := RepeatFailedWrite(func() error { return addUserIpRows(batch) })
		if err == nil {
			u.written(batch)
			continue
		}
		failure = err
		if databaseUnreachable(err) {
			// The others would wait as long.
			u.putBack(rows)
			kept += len(rows)
			rows = nil
		}
		if IsWriteResultUnknown(err) {
			// Perhaps they were written. The address must not be missing, but
			// nothing may count twice: they are written again without the sums.
			for i := range batch {
				batch[i].Requests, batch[i].Errors, batch[i].Quota = 0, 0, 0
			}
		}
		u.putBack(batch)
		kept += len(batch)
	}
	if failure != nil {
		common.SysError(common.LogText("IP addresses of API calls: %d records are kept for the next save: %v", kept, failure))
	}
}

// addUserIpRows adds rows to those of the table in one statement. Each server
// only sends what it counted itself, so it does not matter how many write.
func addUserIpRows(rows []UserIpUsage) error {
	ctx, cancel := context.WithTimeout(context.Background(), saveAnswerLimit)
	defer cancel()
	added := func(column string) string { return "excluded." + column }
	if common.UsingMainDatabase(common.DatabaseTypeMySQL) {
		added = func(column string) string { return "VALUES(" + column + ")" }
	}
	set := func(column string, value string) clause.Assignment {
		return clause.Assignment{Column: clause.Column{Name: column}, Value: gorm.Expr(value)}
	}
	sum := func(column string) clause.Assignment {
		return set(column, "user_ip_usages."+column+" + "+added(column))
	}
	latest := func(column string) clause.Assignment {
		return set(column, "CASE WHEN "+added("last_at")+" >= user_ip_usages.last_at THEN "+added(column)+" ELSE user_ip_usages."+column+" END")
	}
	// save logs the error. GORM would log every row with it.
	return unprepared(ctx).Session(&gorm.Session{Logger: logger.Discard}).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "user_id"}, {Name: "day"}, {Name: "token_id"}, {Name: "ip"}},
		DoUpdates: clause.Set{
			sum("requests"), sum("errors"), sum("quota"),
			set("first_at", "CASE WHEN "+added("first_at")+" < user_ip_usages.first_at THEN "+added("first_at")+" ELSE user_ip_usages.first_at END"),
			// MySQL sets one after the other, so last_at comes last.
			latest("user_agent"), latest("last_at"),
		},
	}).Create(&rows).Error
}

func userIpsUnsaved() bool {
	userIps.Lock()
	defer userIps.Unlock()
	return len(userIps.unsaved) > 0
}

// logUnsavedUserIps logs, when the server stops, how much of the addresses did
// not reach the table, what a save is still writing included.
func logUnsavedUserIps() {
	userIps.Lock()
	defer userIps.Unlock()
	if left := len(userIps.unsaved) + userIps.writing; left > 0 {
		common.SysError(common.LogText("IP addresses of API calls: %d records were not saved before the exit", left))
	}
}

// StartUserIpSaving writes the addresses every few seconds, and on a master node
// deletes the days that are older than common.UserIpRecordDays: once a day, and
// soon after root shortened the time.
func StartUserIpSaving() {
	go func() {
		for {
			time.Sleep(userIpSaveInterval)
			SaveUserIps()
		}
	}()
	if !common.IsMasterNode {
		return
	}
	go func() {
		done := int64(0)
		for {
			time.Sleep(5 * time.Minute)
			if oldest := oldestUserIpDay(common.UserIpRecordDays); oldest != done {
				if err := DeleteUserIpsBefore(oldest); err != nil {
					common.SysError(common.LogText("failed to delete old IP addresses of API calls: %v", err))
					continue
				}
				done = oldest
			}
		}
	}()
}

// oldestUserIpDay is the first of the last days, today included.
func oldestUserIpDay(days int) int64 {
	return BeijingDayStart(common.GetTimestamp()) - int64(days-1)*24*60*60
}

// DeleteUserIpsBefore deletes the days before the given one a few rows at a
// time, so that the servers that write new ones do not wait.
func DeleteUserIpsBefore(day int64) error {
	for {
		var deleted int64
		err := RepeatFailedWrite(func() error {
			ctx, cancel := context.WithTimeout(context.Background(), saveAnswerLimit)
			defer cancel()
			db := unprepared(ctx)
			old := db.Where("day < ?", day).Order("day").Limit(userIpBatch)
			if !common.UsingMainDatabase(common.DatabaseTypeMySQL) {
				// Only MySQL has DELETE with LIMIT.
				old = db.Where("(user_id, day, token_id, ip) IN (?)", old.Model(&UserIpUsage{}).Select("user_id, day, token_id, ip"))
			}
			result := old.Delete(&UserIpUsage{})
			deleted = result.RowsAffected
			return result.Error
		})
		if err != nil || deleted < int64(userIpBatch) {
			return err
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// CountLogIps returns how many usage logs have an address, whoever wanted it
// recorded.
func CountLogIps() (count int64, err error) {
	err = LOG_DB.Model(&Log{}).Where("ip <> ''").Count(&count).Error
	return count, err
}

// ClearSiteIps removes the addresses that the site recorded for root from the
// usage logs, and leaves those that their users wanted. It goes from the newest
// logs back, a few thousand at a time, so that nobody waits for it; progress is
// told after each part. Run again after an error, it goes on.
func ClearSiteIps(progress func(looked int64, cleared int64)) error {
	if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		return errors.New("the usage logs are in ClickHouse, which this command cannot change")
	}
	var last int64
	if err := LOG_DB.Model(&Log{}).Select("COALESCE(MAX(id), 0)").Scan(&last).Error; err != nil {
		return err
	}
	var looked, cleared int64
	for last > 0 {
		var ids []int64
		if err := LOG_DB.Model(&Log{}).Where("id <= ?", last).Order("id DESC").Limit(1).Offset(siteIpsAtOnce).Pluck("id", &ids).Error; err != nil {
			return err
		}
		next := int64(0) // all that are left
		if len(ids) > 0 {
			next = ids[0]
		}
		err := RepeatFailedWrite(func() error {
			result := autocommit(LOG_DB).Model(&Log{}).Where("id > ? AND id <= ? AND ip <> '' AND other LIKE ?", next, last, `%"`+logOtherSiteIpKey+`":true%`).Update("ip", "")
			cleared += result.RowsAffected
			return result.Error
		})
		if err != nil {
			return err
		}
		last, looked = next, looked+int64(siteIpsAtOnce)
		progress(looked, cleared)
	}
	return nil
}
