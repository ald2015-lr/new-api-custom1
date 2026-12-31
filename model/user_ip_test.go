package model

import (
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"

	"github.com/gin-gonic/gin"
	"github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// useUserIps gives the test the table and a server that has counted nothing.
func useUserIps(t *testing.T) {
	t.Helper()
	require.NoError(t, DB.AutoMigrate(&UserIpUsage{}))
	previous, previousPause := userIps, writeRepeatPause
	userIps, writeRepeatPause = newUserIpCounter(), time.Millisecond
	t.Cleanup(func() { userIps, writeRepeatPause = previous, previousPause })
}

func userIpRows(t *testing.T) (rows []UserIpUsage) {
	t.Helper()
	require.NoError(t, DB.Order("user_id, day, token_id, ip").Find(&rows).Error)
	return rows
}

// countAt is userIpCounter.add at a time of the test.
func (u *userIpCounter) countAt(at int64, userId, tokenId int, ip string, quota int, agent string) {
	u.Lock()
	defer u.Unlock()
	u.addAtLocked(at, userIpKey{userId: userId, tokenId: tokenId, ip: ip}, userIpCount{requests: 1, quota: int64(quota), agent: agent})
}

func TestRequestIP(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const visitor, edge, edge6 = "203.0.113.7", "173.245.48.9", "2606:4700::6810:1"
	for _, tc := range []struct {
		name, peer, forwarded string
		told                  []string
		want                  string
	}{
		{"direct", "198.51.100.3:1", "", nil, "198.51.100.3"},
		{"nginx", "127.0.0.1:1", visitor, nil, visitor},
		{"cloudflare", edge + ":1", "", []string{visitor}, visitor},
		{"cloudflare over IPv6", "[" + edge6 + "]:1", "", []string{"2001:DB8::0001"}, "2001:db8::1"},
		{"cloudflare, nginx and another proxy", "127.0.0.1:1", visitor + ", " + edge + ", 127.0.0.1", []string{visitor}, visitor},
		{"cloudflare without the header", "127.0.0.1:1", edge, nil, edge},
		{"cloudflare with something else in it", "127.0.0.1:1", edge, []string{"unknown"}, edge},
		{"cloudflare with two headers", "127.0.0.1:1", edge, []string{visitor, "203.0.113.8"}, edge},
		{"cloudflare with a zone", "127.0.0.1:1", edge, []string{"fe80::1%eth0"}, edge},
		{"a forged header without cloudflare", "198.51.100.3:1", "", []string{visitor}, "198.51.100.3"},
		{"a forged header behind nginx", "127.0.0.1:1", "198.51.100.3", []string{visitor}, "198.51.100.3"},
		{"a forged cloudflare address behind nginx", "127.0.0.1:1", edge + ", 198.51.100.3", []string{visitor}, "198.51.100.3"},
		{"forged headers of somebody nobody trusts", "198.51.100.3:1", edge, []string{visitor}, "198.51.100.3"},
		{"no address", "", "", []string{visitor}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := gin.New()
			trusted, _, err := common.ResolveTrustedProxies("")
			require.NoError(t, err)
			require.NoError(t, common.ConfigureTrustedProxies(engine, trusted))
			got, clientIP := "", ""
			engine.GET("/", func(c *gin.Context) {
				got, clientIP = RequestIP(c), c.ClientIP()
				assert.Equal(t, got, RequestIP(c))
			})
			request := httptest.NewRequest(http.MethodGet, "/", nil)
			request.RemoteAddr = tc.peer
			if tc.forwarded != "" {
				request.Header.Set("X-Forwarded-For", tc.forwarded)
			}
			for _, told := range tc.told {
				request.Header.Add("CF-Connecting-IP", told)
			}
			engine.ServeHTTP(httptest.NewRecorder(), request)
			assert.Equal(t, tc.want, got)
			if strings.HasPrefix(tc.name, "cloudflare") {
				assert.Contains(t, []string{edge, edge6}, clientIP, "rate limits and the audit log keep what they had")
			}
		})
	}
}

func TestIPNetwork(t *testing.T) {
	for ip, want := range map[string]string{
		"203.0.113.7": "203.0.113.7", " 203.0.113.7 ": "203.0.113.7", "::ffff:203.0.113.7": "203.0.113.7",
		"2001:db8:1:2:3:4:5:6": "2001:db8:1:2::/64", "2001:db8:1:2:ffff::1": "2001:db8:1:2::/64", "2001:DB8:1:2::/64": "2001:db8:1:2::/64",
		"2001:db8::1": "2001:db8::/64", "2001:db8:1:3::1": "2001:db8:1:3::/64",
		"": "", "example.com": "", "203.0.113.0/24": "", "203.0.113.7/64": "", "2001:db8::/48": "", "fe80::1%eth0": "", "1' OR '1'='1": "",
	} {
		assert.Equal(t, want, IPNetwork(ip), ip)
	}
}

// Two servers add to the same rows at the same moment. Nothing is lost, and
// nothing counts twice.
func TestUserIpsOfTwoServersAddUpDatabaseMatrix(t *testing.T) {
	const users, tokens, addresses, rounds = 5, 4, 15, 12
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			useUsageDB(t, dialect)
			useUserIps(t)
			start := BeijingDayStart(1_800_000_000)
			var wg sync.WaitGroup
			servers := []*userIpCounter{newUserIpCounter(), newUserIpCounter()}
			for n, server := range servers {
				wg.Go(func() {
					for round := range rounds {
						for user := range users {
							for token := range tokens {
								for address := range addresses {
									at := start + int64(100*round+n)
									server.countAt(at, user+1, token, fmt.Sprintf("192.0.2.%d", address), 7, fmt.Sprintf("client/%d", at))
								}
							}
						}
						server.save()
					}
				})
			}
			wg.Wait()
			for _, server := range servers {
				for range 20 { // what a deadlock refused three times
					server.save()
				}
				assert.Empty(t, server.unsaved)
			}
			rows := userIpRows(t)
			require.Len(t, rows, users*tokens*addresses)
			last := start + 100*(rounds-1) + 1
			for _, row := range rows {
				require.Equal(t, UserIpUsage{
					UserId: row.UserId, Day: start, TokenId: row.TokenId, Ip: row.Ip,
					Requests: 2 * rounds, Quota: 2 * rounds * 7, FirstAt: start, LastAt: last, UserAgent: fmt.Sprintf("client/%d", last),
				}, row)
			}

			// The largest numbers and a client that sends anything.
			at := start + 24*60*60
			servers[0].countAt(at, 1, 1, "2001:db8:1:2::/64", math.MaxInt32, "\x00\xff 客户端 \U0001F600 agent\r\n"+strings.Repeat("x", 1<<20))
			servers[0].countAt(at-60, 1, 1, "2001:db8:1:2::/64", math.MaxInt32, "earlier")
			servers[0].save()
			servers[1].countAt(at-120, 1, 1, "2001:db8:1:2::/64", math.MaxInt32, "earliest")
			servers[1].save()
			rows = userIpRows(t)
			require.Len(t, rows, users*tokens*addresses+2)
			var newest []UserIpUsage
			require.NoError(t, DB.Where("ip = ?", "2001:db8:1:2::/64").Order("day").Find(&newest).Error)
			require.Len(t, newest, 2)
			assert.Equal(t, UserIpUsage{UserId: 1, Day: at, TokenId: 1, Ip: "2001:db8:1:2::/64", Requests: 1, Quota: math.MaxInt32, FirstAt: at, LastAt: at, UserAgent: newest[1].UserAgent}, newest[1])
			assert.Equal(t, 120, len(newest[1].UserAgent))
			assert.True(t, strings.HasPrefix(newest[1].UserAgent, "agentxxx"), newest[1].UserAgent)
			assert.Equal(t, UserIpUsage{UserId: 1, Day: start, TokenId: 1, Ip: "2001:db8:1:2::/64", Requests: 2, Quota: 2 * math.MaxInt32, FirstAt: at - 120, LastAt: at - 60, UserAgent: "earlier"}, newest[0])
		})
	}
}

func TestSaveUserIpsFailures(t *testing.T) {
	const insert = "INSERT INTO `user_ip_usages`"
	deadlock, missing := &mysql.MySQLError{Number: 1213}, &mysql.MySQLError{Number: 1146}
	for _, tc := range []struct {
		name  string
		fault func(string, bool) error
		// after the save that failed, and after the next one with one more request
		first, second int64
		logged        string
	}{
		{"a deadlock is repeated", failOnce(insert, false, deadlock), 1, 2, ""},
		{"a refused batch is kept", failOnce(insert, false, missing), 0, 2, "1 records are kept for the next save"},
		{"a lost answer does not count twice", failOnce(insert, true, mysql.ErrInvalidConn), 1, 2, "1 records are kept for the next save"},
		{"a lost statement keeps the address", failOnce(insert, false, mysql.ErrInvalidConn), 0, 1, "1 records are kept for the next save"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			faults := useFaultyDB(t)
			useUserIps(t)
			requests := func() (sum int64) {
				for _, row := range userIpRows(t) {
					sum += row.Requests
				}
				return sum
			}
			at := common.GetTimestamp()
			userIps.countAt(at, 1, 2, "192.0.2.1", 5, "client")
			faults.set(tc.fault)
			logs := captureSystemLog(t, SaveUserIps)
			faults.set(nil)
			assert.Equal(t, tc.first, requests())
			if tc.logged == "" {
				assert.NotContains(t, logs, "kept")
			} else {
				assert.Contains(t, logs, tc.logged)
			}
			userIps.countAt(at+1, 1, 2, "192.0.2.1", 5, "client")
			SaveUserIps()
			assert.Equal(t, tc.second, requests())
			require.Len(t, userIpRows(t), 1)
			assert.Equal(t, [3]int64{at, at + 1, 5 * tc.second}, [3]int64{userIpRows(t)[0].FirstAt, userIpRows(t)[0].LastAt, userIpRows(t)[0].Quota})
			assert.False(t, userIpsUnsaved())
		})
	}
}

func TestUserIpsAreSavedDuringShutdown(t *testing.T) {
	faults := useFaultyDB(t)
	useUserIps(t)
	previousInterval := shutdownSaveInterval
	shutdownSaveInterval = time.Millisecond
	t.Cleanup(func() { shutdownSaveInterval = previousInterval })
	at := common.GetTimestamp()
	userIps.countAt(at, 1, 2, "192.0.2.1", 5, "client")
	finish := SaveUsageDuringShutdown()
	require.Eventually(t, func() bool { return len(userIpRows(t)) == 1 }, 10*time.Second, time.Millisecond)
	userIps.countAt(at, 1, 2, "192.0.2.1", 5, "client") // the last request
	<-finish(10 * time.Second)
	assert.Equal(t, int64(10), userIpRows(t)[0].Quota)

	faults.set(func(step string, _ bool) error {
		if step == "connect" || step == "ping" || strings.HasPrefix(step, "INSERT") {
			return mysql.ErrInvalidConn
		}
		return nil
	})
	userIps.countAt(at, 1, 2, "192.0.2.2", 5, "client")
	finish = SaveUsageDuringShutdown()
	var ended <-chan struct{}
	logs := captureSystemLog(t, func() { ended = finish(50 * time.Millisecond) })
	<-ended
	assert.Contains(t, logs, "records were not saved before the exit")
	faults.set(nil)
	assert.Len(t, userIpRows(t), 1)
}

// The addresses must not cost money: when their table is locked, what users paid
// is saved all the same.
func TestLockedUserIpsDoNotHoldUpTheUsageDuringShutdown(t *testing.T) {
	faults := useFaultyDB(t)
	useUserIps(t)
	previousInterval, previousBatch := shutdownSaveInterval, common.BatchUpdateEnabled
	shutdownSaveInterval, common.BatchUpdateEnabled = time.Millisecond, true
	t.Cleanup(func() { shutdownSaveInterval, common.BatchUpdateEnabled = previousInterval, previousBatch })
	require.NoError(t, DB.Create(&User{Id: 1, Username: "alice", Quota: 1000}).Error)
	waits, locked := make(chan struct{}, 1), make(chan struct{})
	faults.set(func(step string, _ bool) error {
		if strings.HasPrefix(step, "INSERT INTO `user_ip_usages`") {
			waits <- struct{}{}
			<-locked
		}
		return nil
	})
	userIps.countAt(common.GetTimestamp(), 1, 2, "192.0.2.1", 5, "client")
	finish := SaveUsageDuringShutdown()
	<-waits
	addNewRecord(BatchUpdateTypeUsedQuota, 1, 777) // the last request
	var ended <-chan struct{}
	logs := captureSystemLog(t, func() { ended = finish(time.Second) })
	assert.NotContains(t, logs, "please correct it")
	assert.Contains(t, logs, "1 records were not saved before the exit")
	var usedQuota int
	require.NoError(t, DB.Model(&User{}).Where("id = 1").Select("used_quota").Scan(&usedQuota).Error)
	assert.Equal(t, 777, usedQuota)
	close(locked)
	<-ended
}

// Somebody who sends each request from another address, and many who do so, fill
// neither the memory nor the table; what they did still adds up.
func TestUserIpsAreBounded(t *testing.T) {
	useUsageDB(t, "sqlite")
	useUserIps(t)
	previousDay, previousMemory := userIpsPerDay, userIpsInMemory
	userIpsPerDay, userIpsInMemory = 3, 8
	t.Cleanup(func() { userIpsPerDay, userIpsInMemory = previousDay, previousMemory })
	day := BeijingDayStart(1_800_000_000)
	for i := range 50 {
		userIps.countAt(day, 1, i%2+1, fmt.Sprintf("192.0.2.%d", i), 1, "client")
		if i%7 == 0 {
			SaveUserIps() // what was written still counts for the limit
		}
	}
	SaveUserIps()
	rows := userIpRows(t)
	require.Len(t, rows, 4)
	assert.Equal(t, UserIpUsage{UserId: 1, Day: day, Requests: 47, Quota: 47, FirstAt: day, LastAt: day, UserAgent: "client"}, rows[0])

	for user := 2; user <= 30; user++ {
		userIps.countAt(day, user, 1, "198.51.100.1", 1, "client")
	}
	assert.Len(t, userIps.entries, 16, "8 addresses, and no more than 8 rows for the others")
	assert.Contains(t, captureSystemLog(t, SaveUserIps), "no room for 17 requests")
	var kept int64
	require.NoError(t, DB.Model(&UserIpUsage{}).Where("user_id > 1 AND ip <> ''").Count(&kept).Error)
	assert.Equal(t, int64(4), kept)

	// The next day begins anew, and what was not written yet stays.
	userIps.countAt(day, 1, 1, "192.0.2.0", 1, "client")
	userIps.countAt(day+24*60*60, 1, 1, "203.0.113.1", 1, "client")
	assert.Len(t, userIps.entries, 2)
	SaveUserIps()
	assert.Equal(t, int64(52), sumOfUserIps(t, 1))

	// A clock that was once a month ahead does not keep every day in memory.
	userIps.countAt(day+30*24*60*60, 1, 1, "203.0.113.1", 1, "client")
	for i := range int64(20) {
		userIps.countAt(day+(2+i)*24*60*60, 1, 1, "203.0.113.1", 1, "client")
		SaveUserIps()
		assert.LessOrEqual(t, len(userIps.entries), 2, "day %d", i)
	}
	var elsewhere int64
	require.NoError(t, DB.Model(&UserIpUsage{}).Where("ip = '' AND day > ?", day).Count(&elsewhere).Error)
	assert.Zero(t, elsewhere, "there was room for each address")
}

func sumOfUserIps(t *testing.T, userId int) (requests int64) {
	t.Helper()
	require.NoError(t, DB.Model(&UserIpUsage{}).Where("user_id = ?", userId).Select("SUM(requests)").Scan(&requests).Error)
	return requests
}

func TestOldUserIpsAreDeletedDatabaseMatrix(t *testing.T) {
	previousBatch, previousDays := userIpBatch, common.UserIpRecordDays
	userIpBatch = 4
	previousOptions := common.OptionMap
	common.OptionMap = map[string]string{}
	t.Cleanup(func() {
		userIpBatch, common.UserIpRecordDays, common.OptionMap = previousBatch, previousDays, previousOptions
	})
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			useUsageDB(t, dialect)
			useUserIps(t)
			today := BeijingDayStart(common.GetTimestamp())
			for age := range int64(10) {
				for user := range 3 {
					userIps.countAt(today-age*24*60*60, user+1, 1, "192.0.2.1", 1, "")
				}
			}
			SaveUserIps()
			require.Len(t, userIpRows(t), 30)
			// Root shortens the time.
			for _, days := range []int{365, 10, 7, 7, 1} {
				require.NoError(t, updateOptionMap(UserIpRecordDaysOptionKey, fmt.Sprint(days)))
				require.NoError(t, DeleteUserIpsBefore(oldestUserIpDay(common.UserIpRecordDays)))
				assert.Len(t, userIpRows(t), 3*min(days, 10), "days %d", days)
			}
			// Somebody wrote nonsense into the database.
			require.NoError(t, updateOptionMap(UserIpRecordDaysOptionKey, "0"))
			assert.Equal(t, 1, common.UserIpRecordDays)
		})
	}
}

func TestUserIpReportsDatabaseMatrix(t *testing.T) {
	previousListed, previousEnabled := userIpsListed, common.UserIpRecordEnabled
	common.UserIpRecordEnabled = true
	t.Cleanup(func() { userIpsListed, common.UserIpRecordEnabled = previousListed, previousEnabled })
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			useUsageDB(t, dialect)
			useUserIps(t)
			require.NoError(t, DB.Create(&[]User{{Id: 1, Username: "alice", AffCode: "a"}, {Id: 2, Username: "bob", AffCode: "b"}, {Id: 3, Username: "carol", AffCode: "c"}}).Error)
			require.NoError(t, DB.Create(&[]Token{{Id: 11, UserId: 1, Key: "k1", Name: "laptop"}, {Id: 12, UserId: 1, Key: "k2", Name: "old key"}, {Id: 21, UserId: 2, Key: "k3", Name: "b"}}).Error)
			require.NoError(t, DB.Delete(&Token{}, 12).Error)
			require.NoError(t, DB.Delete(&User{}, 3).Error)

			empty, err := GetUserIps(t.Context(), 1, 7, UserIpsByLastUse)
			require.NoError(t, err)
			assert.Equal(t, &UserIpReport{Enabled: true, Days: 7, Ips: []*UserIp{}}, empty)

			now := BeijingDayStart(common.GetTimestamp())
			ago := func(days int64) int64 { return now - days*24*60*60 }
			const home, thief, network = "192.0.2.1", "203.0.113.9", "2001:db8:1:2::/64"
			userIps.countAt(ago(20), 1, 11, home, 100, "old client")
			userIps.countAt(ago(3), 1, 11, home, 10, "client")
			userIps.countAt(ago(1), 1, 0, home, 1, "browser")
			userIps.countAt(ago(9), 1, 12, network, 5, "phone")
			userIps.countAt(ago(0), 1, 12, thief, 5000, "script")
			userIps.countAt(ago(0)+5, 1, 13, thief, 0, "script/2")
			userIps.countAt(ago(2), 1, 0, "", 30, "many")
			userIps.countAt(ago(2), 2, 21, thief, 7, "script")
			userIps.countAt(ago(30)+3600, 3, 31, thief, 9, "script") // in the middle of the day
			userIps.countAt(ago(29), 3, 31, thief, 9, "script")
			userIps.countAt(ago(1), 3, 31, home, 9, "script")
			userIps.add(userIpKey{userId: 9, ip: home}, userIpCount{requests: 1, errors: 1})
			SaveUserIps()

			report, err := GetUserIps(t.Context(), 1, 7, UserIpsByLastUse)
			require.NoError(t, err)
			assert.Equal(t, []int64{ago(30) + 3600, ago(20), 2, 5, 0, 5041}, []int64{report.RecordedSince, report.FirstAt, report.Totals.Ips, report.Totals.Requests, report.Totals.Errors, report.Totals.Quota})
			assert.Equal(t, &IpUsage{1, 0, 30, ago(2), ago(2)}, report.Others)
			assert.False(t, report.Truncated)
			require.Len(t, report.Ips, 2)
			assert.Equal(t, UserIp{Ip: thief, IpUsage: IpUsage{2, 0, 5000, ago(0), ago(0) + 5}, UserAgent: "script/2", OtherUsers: 1, Tokens: []IpTokenUsage{
				{Id: 13, Deleted: true, IpUsage: IpUsage{1, 0, 0, ago(0) + 5, ago(0) + 5}},
				{Id: 12, Name: "old key", Deleted: true, IpUsage: IpUsage{1, 0, 5000, ago(0), ago(0)}},
			}}, *report.Ips[0])
			assert.Equal(t, UserIp{Ip: home, IpUsage: IpUsage{2, 0, 11, ago(20), ago(1)}, UserAgent: "browser", OtherUsers: 2, Tokens: []IpTokenUsage{
				{Id: 0, IpUsage: IpUsage{1, 0, 1, ago(1), ago(1)}},
				{Id: 11, Name: "laptop", IpUsage: IpUsage{1, 0, 10, ago(20), ago(3)}},
			}}, *report.Ips[1], "the first use is older than the period")

			// The thief was here a week ago. Since then the user had more addresses
			// than the report lists.
			userIps.countAt(ago(6), 4, 41, thief, 5000, "script")
			userIps.countAt(ago(5), 4, 42, thief, 1, "script")
			for i := range int64(3) {
				userIps.countAt(ago(3)+i, 4, 41, fmt.Sprintf("2001:db8:1:%d::/64", i), 100, "phone")
			}
			SaveUserIps()
			userIpsListed = 2
			for order, want := range map[UserIpOrder][]string{
				UserIpsByLastUse:  {"2001:db8:1:2::/64", "2001:db8:1:1::/64"},
				UserIpsBySpending: {thief, "2001:db8:1:2::/64"},
			} {
				report, err = GetUserIps(t.Context(), 4, 30, order)
				require.NoError(t, err)
				assert.Equal(t, []any{true, 2, int64(4)}, []any{report.Truncated, len(report.Ips), report.Totals.Ips})
				assert.Equal(t, want, []string{report.Ips[0].Ip, report.Ips[1].Ip}, order)
				if order == UserIpsBySpending {
					require.Len(t, report.Ips[0].Tokens, 2)
					assert.Equal(t, 41, report.Ips[0].Tokens[0].Id, "the key that spent the most, not the one used last")
				}
			}
			userIpsListed = 1
			users, err := GetIpUsers(t.Context(), thief, 365)
			require.NoError(t, err)
			assert.Equal(t, []any{true, 1}, []any{users.Truncated, len(users.Users)})
			userIpsListed = previousListed

			users, err = GetIpUsers(t.Context(), thief, 5)
			require.NoError(t, err)
			assert.Equal(t, &IpUserReport{Ip: thief, Days: 5, RecordedSince: ago(30) + 3600, Users: []*IpUser{
				{UserId: 1, Username: "alice", IpUsage: IpUsage{2, 0, 5000, ago(0), ago(0) + 5}, UserAgent: "script/2"},
				{UserId: 2, Username: "bob", IpUsage: IpUsage{1, 0, 7, ago(2), ago(2)}, UserAgent: "script"},
			}}, users)
			users, err = GetIpUsers(t.Context(), thief, 365)
			require.NoError(t, err)
			require.Len(t, users.Users, 4)
			assert.Equal(t, "carol", users.Users[3].Username, "a deleted account")
			users, err = GetIpUsers(t.Context(), "198.51.100.1", 365)
			require.NoError(t, err)
			assert.Equal(t, []*IpUser{}, users.Users)
			failed, err := GetIpUsers(t.Context(), home, 1)
			require.NoError(t, err)
			require.Len(t, failed.Users, 1)
			assert.Equal(t, int64(1), failed.Users[0].Errors)
		})
	}
}

// Without the mark in other the user would see an address he did not ask to
// record, so a log that cannot have the mark gets no address, and one whose mark
// cannot be read shows none.
func TestLogAddressIsHiddenInDoubt(t *testing.T) {
	useUsageDB(t, "sqlite")
	previous := common.UserIpRecordEnabled
	common.UserIpRecordEnabled = true
	t.Cleanup(func() { common.UserIpRecordEnabled = previous })
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
	c.Request.RemoteAddr = "192.0.2.1:1"
	unwritable := NewLogOther()
	unwritable.SetPublic("ratio", math.Inf(1))
	ip, other := logAddress(c, 1, unwritable)
	assert.Equal(t, [2]string{"", ""}, [2]string{ip, other})
	ip, other = logAddress(c, 1, nil)
	assert.Equal(t, [2]string{"192.0.2.1", `{"root_info":{"site_ip":true}}`}, [2]string{ip, other})

	readers := map[string]func([]*Log){"user": func(logs []*Log) { formatUserLogs(logs, 0) }, "admin": AdminLogFormat(false, false), "ops": AdminLogFormat(true, false), "root": FormatRootLogs}
	for other, hidden := range map[string]bool{
		`{"root_info":{"site_ip":true}}`:          true,
		`{"root_info":{"site_ip":false}}`:         true,
		`{"root_info":["site_ip"]}`:               true,
		`{"root_info":{"site_ip":true}`:           true, // cut off
		`{"root_info":{"upstream":"x"},"a":1}`:    false,
		`{"a":{"root_info":{"site_ip":true}}}`:    false,
		`{"site_ip":true}`:                        false,
		`{"admin_info":{"site_ip":true}}`:         false,
		``:                                        false,
		`{"root_info":{"site_ip":true,"up":"x"}}`: true,
		`{"admin_info":{"b":1},"root_info":null}`: false,
	} {
		for reader, format := range readers {
			log := &Log{Ip: "192.0.2.1", Other: other}
			format([]*Log{log})
			if reader == "root" {
				assert.Equal(t, "192.0.2.1", log.Ip, other)
				continue
			}
			assert.Equal(t, hidden, log.Ip == "", "%s: %s", reader, other)
			if hidden {
				assert.NotContains(t, log.Other, "site_ip", reader)
			}
		}
	}
	log := &Log{Ip: "192.0.2.1", Other: `{"root_info":{"site_ip":true,"up":"x"}}`}
	AdminLogFormat(true, false)([]*Log{log})
	assert.JSONEq(t, `{"root_info":{"up":"x"}}`, log.Other)
}

// The filter finds the logs of an IPv6 network by the texts of its addresses,
// wherever the "::" is.
func TestLogsOfNetworkDatabaseMatrix(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			useLogPageDatabase(t, dialect, &Log{})
			var logs []Log
			networks := map[string][]string{}
			for i := range 1 << 9 {
				var address [16]byte
				for group := range 8 {
					address[2*group+1] = byte(i >> group & 1)
				}
				address[15] += byte(i >> 8) // 0, 1 and 2
				if i>>7 == 2 {
					continue // the same as others
				}
				ip := netip.AddrFrom16(address).String()
				logs = append(logs, Log{Ip: ip, CreatedAt: int64(i + 1)})
				networks[IPNetwork(ip)] = append(networks[IPNetwork(ip)], ip)
			}
			logs = append(logs, Log{Ip: "192.0.2.1", CreatedAt: 1}, Log{CreatedAt: 1})
			require.NoError(t, LOG_DB.CreateInBatches(&logs, 100).Error)
			require.Len(t, networks, 16)
			for network, want := range networks {
				query, err := selectLogs(LOG_DB.Model(&Log{}), 0, LogFilter{Ip: network})
				require.NoError(t, err)
				var got []string
				require.NoError(t, query.Pluck("ip", &got).Error)
				assert.ElementsMatch(t, want, got, network)
			}
		})
	}
}

func TestClearSiteIpsDatabaseMatrix(t *testing.T) {
	previousStep := siteIpsAtOnce
	siteIpsAtOnce = 7
	t.Cleanup(func() { siteIpsAtOnce = previousStep })
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			useLogPageDatabase(t, dialect, &Log{})
			var logs []Log
			for i := range 50 {
				log := Log{Id: 3*i*i + 1, Type: LogTypeConsume, Ip: "192.0.2.1", Quota: i, Other: `{"a":1,"root_info":{"node_name":"n","site_ip":true}}`}
				switch i % 5 {
				case 1: // the user wanted it
					log.Other = `{"root_info":{"node_name":"\"site_ip\":true"}}`
				case 2:
					log.Type, log.Other = LogTypeTopup, ""
				case 3:
					log.Ip = ""
				}
				logs = append(logs, log)
			}
			require.NoError(t, LOG_DB.Create(&logs).Error)
			count, err := CountLogIps()
			require.NoError(t, err)
			assert.EqualValues(t, 40, count)
			var cleared int64
			require.NoError(t, ClearSiteIps(func(_, sum int64) { cleared = sum }))
			assert.EqualValues(t, 20, cleared)
			var after []Log
			require.NoError(t, LOG_DB.Order("id").Find(&after).Error)
			for i := range logs {
				if i%5 == 0 || i%5 == 4 {
					logs[i].Ip = ""
				}
			}
			assert.Equal(t, logs, after, "nothing else changes")
		})
	}
}
