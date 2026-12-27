package model

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"

	"gorm.io/gorm"
)

// The log pages of the console search back in time: from the newest logs, in
// periods that grow as long as reading them is fast. After logSearchTime they
// answer with what they found and up to which time they searched, and the page
// goes on from there. So no search fails because it is long, and none keeps the
// database busy for a page that was closed.

// logSearchTime is how long one request searches the logs, counts or adds them
// up. The console sends a read without an answer again after 3 seconds. Tests
// lower it.
var logSearchTime = 2 * time.Second

const (
	// logWindowFirst is the first period a search looks at, in seconds.
	logWindowFirst = int64(3600)
	// logWindowLeast is the shortest one: a search that does not get through it
	// in logSearchTime fails.
	logWindowLeast = int64(60)
	// logNeighbours is how many logs that follow each other in time are read as
	// fast as one that is anywhere.
	logNeighbours = 5
	// logRareTries is how many requests try to read all logs of a rare value
	// (logWalk.rareIndex) before the search goes back by time.
	logRareTries = int64(4)
	// logWindowMost is as good as everything.
	logWindowMost = int64(20 * 366 * 24 * 3600)
	// logWindowTime is how long the read of one period may take, unless it is
	// the shortest or everything.
	logWindowTime = time.Second
	// logNamesFew is how many names a pattern stands for whose logs are searched
	// by their names in any case. When there are more, the search first looks
	// whether their logs are frequent (logWalk.findNames), and knows up to
	// logNamesMost names. The logs of still more are searched in the order of time.
	logNamesFew  = 50
	logNamesMost = 1000
	// logNamesKnown is for how long the names of a pattern are remembered. It has
	// to be much less than logWindowFirst: the logs of the latest hour are
	// searched by the pattern, and nothing else finds a name that came up since.
	logNamesKnown = 10 * time.Minute
	// logSkipAtOnce is how many logs a page skips without counting them first.
	logSkipAtOnce = 1000
)

// logsOfRareValue is how many logs are read at once to find the newest of them,
// while an index does not know their times (logWalk.rareIndex): each is a read of
// the disk. Tests lower it.
var logsOfRareValue = 1000

// logsOfAddress is how many logs with the address, or the network, of the filter
// are read at once when going back in time takes longer (logWalk.longerThan): its
// index has no times. Tests lower it.
var logsOfAddress = 100_000

// logPosition is a place in the logs of a search: after the first skip of those
// up to the second before. A position in the middle of a second is told by a
// number and not by the id of a log, which users do not see. window is how long
// a period to search first; less than logWindowLeast it chooses, and counts the
// requests of logRareTries.
type logPosition struct {
	before int64
	skip   int
	window int64
}

func (p logPosition) String() string {
	return strconv.FormatInt(p.before, 10) + "." + strconv.Itoa(p.skip) + "." + strconv.FormatInt(p.window, 10)
}

func parseLogPosition(text string) (p logPosition, err error) {
	parts := strings.Split(text, ".")
	if len(parts) != 3 {
		return p, errLogPosition
	}
	p.before, err = strconv.ParseInt(parts[0], 10, 64)
	if err == nil {
		p.skip, err = strconv.Atoi(parts[1])
	}
	if err == nil {
		p.window, err = strconv.ParseInt(parts[2], 10, 64)
	}
	if err != nil || p.before <= 0 || p.skip < 0 || p.window < 0 {
		return p, errLogPosition
	}
	return p, nil
}

var errLogPosition = common.NewMessage("This page of the logs cannot be opened. Search again.")

// LogSearch is one request of the log pages.
type LogSearch struct {
	Filter LogFilter
	UserId int  // whose logs
	All    bool // instead of UserId: those of all users
	Viewer int  // who asks
	// Position is where the search goes on: LogSearchPage.Next or LogSum.Next.
	// Without one it begins with the newest log.
	Position string
	Skip     int // without Position, how many of the newest logs to leave out
	Num      int // logs per page
	// FirstNumber is how many logs the pages show before these: a user's own
	// logs are numbered.
	FirstNumber int
}

// LogSearchPage is a page of logs, newest first.
type LogSearchPage struct {
	Logs []*Log
	// Next is where the logs after these begin. It is empty when there are none.
	Next string
	// SearchedTo is set when the time was up before the page was full: every
	// log since then was searched, none before it.
	SearchedTo int64
}

// LogSum is what the logs of a search add up to.
type LogSum struct {
	Quota int64
	// Next and SearchedTo as in LogSearchPage; Quota is then that of the part
	// searched by this request.
	Next       string
	SearchedTo int64
}

// logGate bounds how many searches run at the same time on this server, and how
// many of one user, so that they leave the connections and the database to the
// requests of the API.
type logGate struct {
	total, perUser int

	mu      sync.Mutex
	running map[int]int // by user
	all     int
}

var (
	logPageGate  = &logGate{total: 16, perUser: 3}
	logTotalGate = &logGate{total: 6, perUser: 2}
)

// enter waits until the user may search, at most until the deadline.
func (g *logGate) enter(ctx context.Context, userId int, deadline time.Time) (leave func(), ok bool) {
	for {
		g.mu.Lock()
		if g.all < g.total && g.running[userId] < g.perUser {
			if g.running == nil {
				g.running = map[int]int{}
			}
			g.all++
			g.running[userId]++
			g.mu.Unlock()
			return func() {
				g.mu.Lock()
				defer g.mu.Unlock()
				g.all--
				if g.running[userId]--; g.running[userId] == 0 {
					delete(g.running, userId)
				}
			}, true
		}
		g.mu.Unlock()
		if time.Now().After(deadline) {
			return nil, false
		}
		select {
		case <-ctx.Done():
			return nil, false
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// searchIndexes names the indexes that find the logs of a filter in the order
// of the lists; the database chooses among them. whole reports that one of them
// finds nothing but logs that match, so that the whole period may be searched at
// once.
func (f LogFilter) searchIndexes(userId int) (indexes []string, whole bool) {
	// There are only a few logs with one of these ids.
	if f.RequestId != "" {
		return []string{"idx_logs_request_id"}, true
	}
	if f.UpstreamRequestId != "" {
		return []string{"idx_logs_upstream_request_id"}, true
	}
	usable := usableLogIndexes()
	if userId != 0 {
		// selectLogs asks for the logs of the account, whatever their names.
		f.Username, f.usernames = "", nil
	}
	conditions := 0 // ExcludeTypes leaves out only a few logs
	for _, set := range []bool{f.Type != LogTypeUnknown, f.ModelName != "", f.TokenName != "", f.Channel != 0, f.Group != "", f.Username != "", f.Ip != ""} {
		if set {
			conditions++
		}
	}
	if userId != 0 {
		// The first has every column a filter asks for.
		for _, index := range []string{"idx_logs_user_usage", "idx_logs_user_id"} {
			if usable[index] {
				indexes = append(indexes, index)
				break
			}
		}
		if len(indexes) == 0 {
			return nil, false
		}
		if conditions == 0 {
			return indexes, true
		}
	}
	if conditions == 0 {
		return nil, true
	}
	for _, index := range f.valueIndexes() {
		if usable[index] {
			indexes = append(indexes, index)
		}
	}
	if userId != 0 {
		// The others have the user too. They find at once that somebody with very
		// many logs has only a few of a value, or none.
		if f.Type != LogTypeUnknown && usable["idx_created_at_type"] {
			indexes = append(indexes, "idx_created_at_type")
		}
		return indexes, false
	}
	if f.Channel != 0 && slices.Contains(f.valueIndexes(), "idx_logs_model_name") && usable["index_username_model_name"] {
		return []string{"index_username_model_name"}, conditions == 2 && len(f.modelNames) == 0
	}
	whole = conditions == 1 && len(indexes) == 1 && len(f.modelNames)+len(f.usernames) == 0
	if f.Type != LogTypeUnknown && conditions == 1 && !usable["idx_created_at_type"] && f.StartTimestamp == f.EndTimestamp {
		// MySQL 8.0 reads the former index in the wrong direction when it has
		// nothing but the logs of one second: the page would begin with the
		// oldest of them.
		return []string{"idx_created_at_id"}, true
	}
	if f.Type != LogTypeUnknown {
		whole = conditions == 1 && usable["idx_created_at_type"]
		// With its former columns it answers the search for a type alone, but
		// only by going through all logs of the period.
		if conditions == 1 || usable["idx_created_at_type"] {
			indexes = append(indexes, "idx_created_at_type")
		}
	}
	return indexes, whole
}

// valueIndexes names the indexes that begin with a column the filter knows the
// values of.
func (f LogFilter) valueIndexes() (indexes []string) {
	exact := func(value string) bool { return value != "" && !strings.Contains(value, "%") }
	for _, filter := range []struct {
		index string
		set   bool
	}{
		{"idx_logs_channel_id", f.Channel != 0},
		{"idx_logs_model_name", exact(f.ModelName) || len(f.modelNames) > 0},
		{"idx_logs_username", exact(f.Username) || len(f.usernames) > 0},
		{"idx_logs_token_name", f.TokenName != ""},
		{"idx_logs_group", f.Group != ""},
	} {
		if filter.set {
			indexes = append(indexes, filter.index)
		}
	}
	return indexes
}

// logWalk goes back through the period of a search.
type logWalk struct {
	ctx      context.Context
	userId   int
	filter   LogFilter // EndTimestamp moves back as the walk goes on
	window   int64     // seconds of the next period, as in logPosition
	deadline time.Time
	// firstWindow is what it chooses instead of an hour, or of everything when an
	// index finds nothing but logs that match.
	firstWindow int64
	// wanted is how many logs the search is after, 0 for all of them. A page
	// needs the newest of them, a total just as many.
	wanted int
	page   bool
	slow   bool // a period took its time
	named  bool // the names of all patterns were looked for
	empty  bool // and there are none
	plenty bool // and their logs are more than wanted
	// An index with all logs of a value that has only a few, once it was looked
	// for (rareIndex).
	rare     string
	rareRead bool
	// ofAddress is how many logs with the address idx_logs_ip has, when they are
	// not only a few but could be read, until it is known whether that is the
	// fastest way. tries is how many requests of the search did not get through
	// them (logRareTries).
	ofAddress int
	tries     int64
}

func newLogWalk(ctx context.Context, userId int, filter LogFilter, position logPosition, deadline time.Time) *logWalk {
	if userId != 0 {
		filter.Username = "" // as in selectLogs
	}
	walk := &logWalk{ctx: ctx, userId: userId, filter: filter, window: position.window, deadline: deadline}
	if position.window < logRareTries {
		walk.tries = position.window
	}
	// ClickHouse searches a column quickly by itself.
	walk.named = !strings.Contains(filter.ModelName+filter.Username, "%") || common.UsingLogDatabase(common.DatabaseTypeClickHouse)
	if position.before != 0 && (filter.EndTimestamp == 0 || position.before < filter.EndTimestamp) {
		walk.filter.EndTimestamp = position.before
	}
	return walk
}

// database returns LOG_DB for a query that may take limit. ended reports whether
// an error means that it took longer.
func (w *logWalk) database(limit time.Duration) (db *gorm.DB, ended func(error) bool, cancel context.CancelFunc) {
	parent := w.ctx
	if common.UsingLogDatabase(common.DatabaseTypeMySQL) {
		// It ends the query itself (logPageColumns). It would go on with it
		// all the same after a page was closed, and the connection be lost.
		parent, limit = context.WithoutCancel(w.ctx), limit+logTimeoutMargin
	}
	ctx, cancel := context.WithTimeout(parent, limit)
	return LOG_DB.WithContext(ctx), func(err error) bool {
		return w.ctx.Err() == nil && (logPageError(err, nil) != nil || errors.Is(ctx.Err(), context.DeadlineExceeded))
	}, cancel
}

// run calls read for one period after the other, the latest first, with the
// filter of that period and the indexes for it, until read has enough. all
// reports that read saw the whole period, or has enough; otherwise the time was
// up, and w tells how far it came.
func (w *logWalk) run(read func(db *gorm.DB, filter LogFilter, index string) (enough bool, err error)) (all bool, err error) {
	for first := true; ; first = false {
		if err := w.ctx.Err(); err != nil {
			return false, err
		}
		now := common.GetTimestamp()
		newest := now
		if w.filter.EndTimestamp != 0 {
			newest = min(now, w.filter.EndTimestamp)
		}
		// Names that were not there a moment ago can only be in the latest logs.
		latest := newest > now-logWindowFirst
		if !latest && !w.named {
			if found, err := w.findNames(); err != nil || !found {
				return false, err
			}
			if w.empty || w.plenty {
				return true, nil
			}
		}
		left := time.Until(w.deadline)
		if first {
			// Each request gets a little further, whatever came before.
			left = max(left, logWindowTime/2)
		} else if left < logWindowTime/10 {
			return false, nil
		}
		window := w.window
		indexes, whole := w.filter.searchIndexes(w.userId)
		found := len(indexes) > 0 || whole
		if (!found || w.filter.Ip != "") && w.named {
			if window < logRareTries {
				if err := w.rareIndex(found); err != nil {
					return false, err
				}
			}
			// The latest logs of an address that is in use may fill a page at once.
			if w.ofAddress > 0 && !(w.page && first) {
				longer, err := w.longerThan(w.ofAddress)
				if err != nil {
					return false, err
				}
				if w.ofAddress = 0; longer {
					w.rare, w.window = "idx_logs_ip", w.tries
				}
			}
			if w.rare != "" {
				indexes, window = []string{w.rare}, logWindowMost
			} else if !found && common.UsingLogDatabase(common.DatabaseTypeMySQL) {
				// It would read all logs of the value for each period again.
				indexes = []string{"idx_created_at_id"}
			}
		}
		if window < logWindowLeast {
			window = cmp.Or(w.firstWindow, logWindowFirst)
			if whole && w.firstWindow == 0 {
				window = logWindowMost
			}
		}
		period := w.filter
		if start := newest - window + 1; start > period.StartTimestamp && window < logWindowMost {
			period.StartTimestamp = start
		}
		if latest && !w.named && period.StartTimestamp <= now-logWindowFirst {
			period.StartTimestamp = max(w.filter.StartTimestamp, now-logWindowFirst+1)
		}
		limit := left
		if window > logWindowLeast && window < logWindowMost {
			limit = min(limit, logWindowTime)
		}
		began := time.Now()
		db, ended, cancel := w.database(limit)
		enough, err := read(db, period, strings.Join(indexes, ", "))
		cancel()
		took := time.Since(began)
		if err != nil {
			if !ended(err) {
				return false, err
			}
			if !first && limit < logWindowTime/2 {
				return false, nil // only the rest of the time was too short
			}
			w.slow = true
			if w.rare != "" {
				// The disk is busy, and a shorter period would not help: all of them
				// are read for it too. Those that were read are in the memory of the
				// database, so the next request gets further.
				w.window++
				return false, nil
			}
			if window == logWindowLeast {
				return false, ErrLogSearchTooLong
			}
			if period.StartTimestamp == 0 {
				if err := LOG_DB.WithContext(w.ctx).Model(&Log{}).Select("COALESCE(MIN(created_at), 0)").Scan(&period.StartTimestamp).Error; err != nil {
					return false, err
				}
			}
			w.window = max((newest-period.StartTimestamp+1)/8, logWindowLeast)
			continue
		}
		if enough {
			return true, nil
		}
		if period.StartTimestamp <= w.filter.StartTimestamp {
			return true, nil
		}
		w.filter.EndTimestamp = period.StartTimestamp - 1
		w.slow = w.slow || took >= logWindowTime/3
		switch {
		case took < logWindowTime/8:
			w.window = min(window*8, logWindowMost)
		case took < logWindowTime/3:
			w.window = min(window*2, logWindowMost)
		case took > logWindowTime*2/3:
			w.window = max(window/2, logWindowLeast)
		default:
			w.window = window
		}
	}
}

// position is where the walk goes on. searchedTo is the first second it saw
// everything of.
func (w *logWalk) position(skip int) (next string, searchedTo int64) {
	before := w.filter.EndTimestamp
	if before == 0 {
		before = common.GetTimestamp()
	}
	return logPosition{before, skip, w.window}.String(), before + 1
}

// findNames replaces the patterns of the filter by the names in the logs they
// stand for. The indexes find the logs of a name, but not of a pattern, and a
// pattern without any name needs no search. found is false when the time was up
// before all names were looked at; the next request goes on from there.
func (w *logWalk) findNames() (found bool, err error) {
	w.named = true
	for _, pattern := range []struct {
		column, value, index string
		names                *[]string
	}{
		{"model_name", w.filter.ModelName, "idx_logs_model_name", &w.filter.modelNames},
		{"username", w.filter.Username, "idx_logs_username", &w.filter.usernames},
	} {
		if !strings.Contains(pattern.value, "%") {
			continue
		}
		// Usually the logs of one user, or those that match the other filters, are
		// read faster than the names are found. There are only a few models.
		if !w.slow && (w.userId != 0 || pattern.column == "username") {
			if indexes, _ := w.filter.searchIndexes(w.userId); len(indexes) > 0 {
				w.named = false
				continue
			}
		}
		names, err := w.namesInLogs(pattern.column, pattern.value, logNamesFew)
		if err != nil || !names.complete && len(names.names) <= logNamesFew {
			return false, err
		}
		if len(names.names) > logNamesFew {
			if w.userId != 0 || !usableLogIndexes()[pattern.index] {
				continue
			}
			// The logs of a part of the names may be enough.
			*pattern.names = names.names[:logNamesFew+1]
			frequent, err := w.frequent(pattern.index)
			*pattern.names = nil
			if err != nil {
				return false, err
			}
			if frequent && !w.page {
				w.plenty = true
				return true, nil
			}
			if frequent {
				continue // the order of time finds them faster
			}
			names, err = w.namesInLogs(pattern.column, pattern.value, logNamesMost)
			if err != nil || !names.complete && len(names.names) <= logNamesMost {
				return false, err
			}
			if len(names.names) > logNamesMost {
				continue
			}
		}
		if len(names.names) == 0 {
			w.empty = true
			return true, nil
		}
		*pattern.names = names.names
	}
	return true, nil
}

// frequent reports whether index has as many logs of the filter as the search is
// after: anywhere in its period, or for a page in the next hours to search.
func (w *logWalk) frequent(index string) (bool, error) {
	if w.wanted == 0 {
		return false, nil
	}
	filter := w.filter
	if w.page {
		newest := common.GetTimestamp()
		if filter.EndTimestamp != 0 {
			newest = min(newest, filter.EndTimestamp)
		}
		filter.StartTimestamp = max(filter.StartTimestamp, newest-2*logWindowFirst)
	}
	db, ended, cancel := w.database(logWindowTime / 2)
	defer cancel()
	tx, err := selectLogs(db.Model(&Log{}), w.userId, filter)
	if err != nil {
		return false, err
	}
	found, err := countLogs(tx, logIndexHint(index), w.wanted)
	if err != nil && ended(err) {
		return false, nil
	}
	return int(found) >= w.wanted, err
}

// logNames remembers for a while what namesInLogs found, and how far it came.
var logNames = struct {
	sync.Mutex
	found map[[2]string]foundLogNames
}{found: map[[2]string]foundLogNames{}}

type foundLogNames struct {
	db       *gorm.DB
	began    time.Time // names that came up since may be missing
	names    []string
	after    string // the last name that was looked at
	complete bool   // all were
}

// namesInLogs returns the names of a column that a pattern stands for, or some
// of them when there are more than most. There may be many thousands to look at,
// each with a page of the index of its own, so it does so in steps too.
func (w *logWalk) namesInLogs(column string, value string, most int) (found foundLogNames, err error) {
	key := [2]string{column, value}
	logNames.Lock()
	found = logNames.found[key]
	logNames.Unlock()
	if found.db != LOG_DB || time.Since(found.began) > logNamesKnown {
		found = foundLogNames{db: LOG_DB, began: time.Now()}
	}
	condition, pattern, err := buildLogLikeCondition("name", value)
	if err != nil {
		return found, err
	}
	found.names = slices.Clip(found.names) // others may go on from the same place
	defer func() {
		logNames.Lock()
		defer logNames.Unlock()
		if len(logNames.found) >= 100 {
			clear(logNames.found)
		}
		logNames.found[key] = found
	}()
	const leastStep, mostStep = 20, 5000
	for step, first := 200, true; !found.complete && len(found.names) <= most; first = false {
		left := time.Until(w.deadline)
		if !first && left < logWindowTime/10 {
			return found, nil
		}
		db, ended, cancel := w.database(max(min(left, logWindowTime), logWindowTime/2))
		// Both jump in the index of the column from one name to the next.
		next := db.Table("logs").Distinct(column+" AS name").Where(column+" > ?", found.after).Order(column).Limit(step)
		if !common.UsingLogDatabase(common.DatabaseTypeMySQL) {
			next = db.Raw("WITH RECURSIVE names(name) AS (SELECT MIN("+column+") FROM logs WHERE "+column+" > ? UNION ALL SELECT (SELECT MIN("+column+") FROM logs WHERE "+column+" > names.name) FROM names WHERE names.name IS NOT NULL) SELECT name FROM names WHERE name IS NOT NULL LIMIT ?", found.after, step)
		} else if beginning, _, _ := strings.Cut(pattern, "%"); beginning != "" {
			// All of them are in one place of the index.
			next = next.Where(column+" LIKE ? ESCAPE '!'", beginning+"%")
		}
		var names []struct {
			Name    string
			Matches bool
		}
		began := time.Now()
		err = db.Table("(?) AS names", next).Select(logPageColumns(db, "name, "+condition+" AS matches", ""), pattern).Order("name").Scan(&names).Error
		cancel()
		switch {
		case err != nil && !ended(err):
			return found, err
		case err != nil && step == leastStep:
			return found, ErrLogSearchTooLong
		case err != nil:
			step = max(step/5, leastStep)
			continue
		}
		for _, name := range names {
			found.after = name.Name
			if name.Matches {
				found.names = append(found.names, name.Name)
			}
		}
		found.complete = len(names) < step
		if time.Since(began) < logWindowTime/4 {
			step = min(step*3, mostStep)
		}
	}
	return found, nil
}

// rareIndex finds a value of the filter that has only a few logs in all. Until
// the indexes were built again with the times (BuildLargeIndexes) the newest of
// them is found by reading them all, which is faster than going back through the
// logs of everybody. The index of the addresses never knows the times, so it is
// also of use for an address with more logs (ofAddress). With addressOnly there
// is another index that finds the logs in their order.
func (w *logWalk) rareIndex(addressOnly bool) error {
	if w.rareRead || !common.UsingLogDatabase(common.DatabaseTypeMySQL) {
		return nil // the other databases know that by themselves
	}
	w.rareRead = true
	most := logsOfRareValue
	if w.wanted == 0 {
		most *= 5 // going back by time would read very many others for a sum
	}
	indexes := w.filter.valueIndexes()
	if w.userId != 0 {
		indexes = []string{"idx_logs_user_id"}
	}
	if addressOnly {
		indexes = nil
	}
	if w.filter.Ip != "" {
		indexes = append([]string{"idx_logs_ip"}, indexes...)
	}
	for _, index := range indexes {
		var value LogFilter
		userId, limit := w.userId, most
		switch index {
		case "idx_logs_channel_id":
			value.Channel = w.filter.Channel
		case "idx_logs_model_name":
			value.ModelName, value.modelNames = w.filter.ModelName, w.filter.modelNames
		case "idx_logs_username":
			value.Username, value.usernames = w.filter.Username, w.filter.usernames
		case "idx_logs_token_name":
			value.TokenName = w.filter.TokenName
		case "idx_logs_group":
			value.Group = w.filter.Group
		case "idx_logs_ip":
			value.Ip, userId = w.filter.Ip, 0 // the index does not have the user
			limit = max(most, logsOfAddress)
		}
		db, ended, cancel := w.database(logWindowTime)
		tx, err := selectLogs(db.Model(&Log{}), userId, value)
		var found int64
		if err == nil {
			found, err = countLogs(tx, logIndexHint(index), limit+1)
		}
		cancel()
		switch {
		case err != nil && !ended(err):
			return err
		case err != nil || int(found) > limit:
		case int(found) <= most:
			w.rare, w.ofAddress = index, 0
			return nil
		default:
			w.ofAddress = int(found)
		}
	}
	return nil
}

// longerThan reports whether going back through the rest of the period, the logs
// of the user or of everybody, takes longer than to read count logs that are
// anywhere. The indexes with times know that without the logs.
func (w *logWalk) longerThan(count int) (bool, error) {
	index, userId, most := "idx_created_at_id", 0, count*logNeighbours
	if own, _ := (LogFilter{}).searchIndexes(w.userId); len(own) > 0 {
		index, userId, most = own[0], w.userId, count
	}
	db, ended, cancel := w.database(logWindowTime)
	defer cancel()
	tx, err := selectLogs(db.Model(&Log{}), userId, LogFilter{StartTimestamp: w.filter.StartTimestamp, EndTimestamp: w.filter.EndTimestamp})
	if err != nil {
		return false, err
	}
	found, err := countLogs(tx, logIndexHint(index), most+1)
	if err != nil && ended(err) {
		return true, nil
	}
	return int(found) > most, err
}

// owner returns the user whose logs to search, 0 for all users.
func (search LogSearch) owner() (userId int, err error) {
	if search.All {
		return logUserId(search.Filter.Username)
	}
	if search.UserId <= 0 {
		return 0, errors.New("no user to search the logs of") // nobody is not everybody
	}
	return search.UserId, nil
}

// begin prepares a search. ok is false when so many others run that it did not
// get its turn in time; walk then tells where it would have begun.
func (search LogSearch) begin(ctx context.Context, gate *logGate) (walk *logWalk, position logPosition, leave func(), ok bool, err error) {
	if search.Position != "" {
		if position, err = parseLogPosition(search.Position); err != nil {
			return nil, position, nil, false, err
		}
	} else {
		position.skip = max(search.Skip, 0)
	}
	userId, err := search.owner()
	if err != nil {
		return nil, position, nil, false, err
	}
	deadline := time.Now().Add(logSearchTime)
	walk = newLogWalk(ctx, userId, search.Filter, position, deadline)
	if leave, ok = gate.enter(ctx, search.Viewer, deadline); !ok {
		err = ctx.Err()
	}
	return walk, position, leave, ok, err
}

// SearchLogs returns a page of the logs that match, newest first: with the names
// of their channels, or a user's own logs shaped for that user.
func SearchLogs(ctx context.Context, search LogSearch) (LogSearchPage, error) {
	page, err := search.find(ctx)
	switch {
	case err != nil:
	case !search.All:
		formatUserLogs(page.Logs, search.FirstNumber)
	default:
		if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
			assignDisplayLogIds(page.Logs, search.FirstNumber)
		}
		err = fillChannelNames(page.Logs)
	}
	return page, err
}

func (search LogSearch) find(ctx context.Context) (page LogSearchPage, err error) {
	page.Logs = []*Log{}
	_, search.Num = boundLogPage(0, search.Num)
	walk, position, leave, ok, err := search.begin(ctx, logPageGate)
	if err != nil {
		return page, err
	}
	skip := position.skip
	walk.page, walk.wanted = true, skip+search.Num+1
	if !ok {
		page.Next, page.SearchedTo = walk.position(skip)
		return page, nil
	}
	defer leave()
	all, err := walk.run(func(db *gorm.DB, filter LogFilter, index string) (bool, error) {
		tx, err := selectLogs(db, walk.userId, filter)
		if err != nil {
			return false, err
		}
		// skipped takes the logs of this period off skip when it has no more.
		skipped := func() (bool, error) {
			found, err := countLogs(tx.Model(&Log{}), logIndexHint(index), skip)
			skip -= int(found)
			return skip > 0, err
		}
		if skip > logSkipAtOnce {
			if index == "" {
				// Whole rows are not to be read only to be skipped.
				index = "idx_created_at_id"
			}
			before := skip
			if more, err := skipped(); err != nil || more {
				return false, err
			}
			skip = before
		}
		found, err := findLogPage(tx, index, newestLogsFirst(), skip, search.Num+1-len(page.Logs))
		if err != nil {
			return false, err
		}
		if len(found) > 0 {
			skip = 0
		} else if skip > 0 {
			if _, err := skipped(); err != nil {
				return false, err
			}
		}
		page.Logs = append(page.Logs, found...)
		return len(page.Logs) > search.Num, nil
	})
	if err != nil {
		return page, err
	}
	if len(page.Logs) > search.Num {
		page.Logs = page.Logs[:search.Num]
		page.Next, err = search.after(walk, page.Logs)
		return page, err
	}
	if !all {
		page.Next, page.SearchedTo = walk.position(skip)
	}
	return page, nil
}

// after returns the position after the last of logs.
func (search LogSearch) after(walk *logWalk, logs []*Log) (string, error) {
	last := logs[len(logs)-1]
	position := logPosition{before: last.CreatedAt, window: walk.window}
	for i := len(logs) - 1; i >= 0 && logs[i].CreatedAt == last.CreatedAt; i-- {
		position.skip++
	}
	if position.skip < len(logs) {
		return position.String(), nil
	}
	// All are of the same second, and others of that second may come before them.
	filter := walk.filter
	filter.StartTimestamp, filter.EndTimestamp = last.CreatedAt, last.CreatedAt
	db, _, cancel := walk.database(logWindowTime)
	defer cancel()
	tx, err := selectLogs(db, walk.userId, filter)
	if err != nil {
		return "", err
	}
	if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		tx = tx.Where("logs.request_id >= ?", last.RequestId)
	} else {
		tx = tx.Where("logs.id >= ?", last.Id)
	}
	var count int64
	err = tx.Model(&Log{}).Select(logPageColumns(db, "count(*)", "")).Scan(&count).Error
	position.skip = int(count)
	return position.String(), logPageError(err, err)
}

// CountLogs counts the logs that match up to LogCountCap. atLeast reports that
// more match, or may match: the time was up.
func CountLogs(ctx context.Context, search LogSearch) (total int64, atLeast bool, err error) {
	search.Position, search.Skip = "", 0
	walk, _, leave, ok, err := search.begin(ctx, logTotalGate)
	if err != nil || !ok {
		return 0, true, err
	}
	defer leave()
	walk.wanted = LogCountCap + 1
	all, err := walk.run(func(db *gorm.DB, filter LogFilter, index string) (bool, error) {
		tx, err := selectLogs(db, walk.userId, filter)
		if err != nil {
			return false, err
		}
		found, err := countLogs(tx.Model(&Log{}), logIndexHint(index), LogCountCap+1-int(total))
		if err == nil {
			total += found
		}
		return total > int64(LogCountCap), err
	})
	if walk.plenty || total > int64(LogCountCap) {
		return int64(LogCountCap), true, err
	}
	return total, !all, err
}

// SumLogs adds up the consumption the filter matches. It knows no request ids.
func SumLogs(ctx context.Context, search LogSearch) (sum LogSum, err error) {
	walk, _, leave, ok, err := search.begin(ctx, logTotalGate)
	if err != nil {
		return sum, err
	}
	if !ok {
		sum.Next, sum.SearchedTo = walk.position(0)
		return sum, nil
	}
	defer leave()
	walk.filter.Type = LogTypeUnknown // only consumption counts, whatever the list shows
	hourly := walk.filter.summedByHour(walk.userId)
	walk.named = walk.named || hourly
	// All logs that match are read, unless their hours were added up.
	if walk.firstWindow = 24 * logWindowFirst; hourly {
		walk.firstWindow = logWindowMost
	}
	all, err := walk.run(func(db *gorm.DB, filter LogFilter, index string) (bool, error) {
		quota, err := sumQuota(db, walk.userId, filter, index)
		if err == nil {
			sum.Quota += quota
		}
		return false, err
	})
	if err == nil && !all {
		sum.Next, sum.SearchedTo = walk.position(0)
	}
	return sum, err
}

// logIndexHint makes MySQL read the logs in one of the indexes, a list with
// commas between them. A server without the index, or without such hints,
// ignores it.
func logIndexHint(indexes string) string {
	if indexes == "" || !common.UsingLogDatabase(common.DatabaseTypeMySQL) {
		return ""
	}
	return "INDEX(logs " + indexes + ")"
}
