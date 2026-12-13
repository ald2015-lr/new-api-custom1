package novelai

import (
	"sync"
	"time"

	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/service"

	"github.com/bytedance/gopkg/util/gopool"
)

// The console shows the last reading of each key's account (see
// model.NovelAIKeyReading). The relay reads a key's account anyway before it
// prices a request on NovelAI's own host; this file hands those reads on,
// without reading anything more and without changing what the relay prices,
// picks or bills. Each node gathers the readings of a channel and writes them
// at once when a key's state changes (a key used up shows up as soon as a
// request reads it), otherwise at most every readingPersistInterval; a loop
// writes readings left waiting once the traffic stops.

var (
	// readingPersistInterval is how often a node writes the readings of a
	// channel whose keys keep their states, and readingFlushTick how often
	// it looks for readings left waiting. Tests change them.
	readingPersistInterval = 10 * time.Minute
	readingFlushTick       = time.Minute
	// readingForgetAfter is how long a node keeps what it last wrote for a
	// channel without traffic.
	readingForgetAfter = 24 * time.Hour
	// recordReadings stores a channel's readings off the request's path.
	// Tests catch them.
	recordReadings = func(channelID int, updates []model.NovelAIReadingUpdate) {
		gopool.Go(func() { _, _ = service.RecordNovelAIReadings(channelID, updates) })
	}

	readingsMu        sync.Mutex
	readingsByChannel = map[int]*channelReadings{}
	readingsLoop      sync.Once
)

// channelReadings is what a node holds of a channel's readings: those
// waiting to be written by key index, and for each key the fetch time and
// state it last took.
type channelReadings struct {
	pending   map[int]model.NovelAIReadingUpdate
	fetchedAt map[int]time.Time
	states    map[int]string
	written   time.Time
}

// AccountReading is the console's reading of a key's account fetched at at:
// what NovelAI answered, and when the V5 allowance is expected back
// (V5Recovery). The Anlas split is kept only while it adds up to the Anlas,
// which a 402 may have replaced.
func AccountReading(s *Subscription, at time.Time, source string) model.NovelAIKeyReading {
	reading := model.NovelAIKeyReading{ReadAt: at.Unix(), Source: source, Tier: s.Tier, Active: s.Active, GracePeriod: s.GracePeriod, ExpiresAt: s.ExpiresAt}
	if s.Anlas != nil {
		reading.Anlas = new(*s.Anlas)
		if s.AnlasFixed != nil && s.AnlasPurchased != nil && *s.AnlasFixed+*s.AnlasPurchased == *s.Anlas {
			reading.AnlasFixed, reading.AnlasPurchased = new(*s.AnlasFixed), new(*s.AnlasPurchased)
		}
	}
	if s.Usage != nil {
		reading.Usage = &model.NovelAIUsageReading{Percent: s.Usage.Percent, PurchasedPercent: s.Usage.PurchasedPercent, Negative: s.Usage.Negative,
			SecondsPerPercent: s.Usage.RefillPeriod.Seconds()}
	}
	if wait, ok := s.V5Recovery(); ok {
		reading.RecoverAt = at.Add(wait).Unix()
	}
	return reading
}

// noteKeyReading hands the account the attempt's key was priced by, fetched
// at at, to the console. Only values leave the request.
func noteKeyReading(info *relaycommon.RelayInfo, account *Subscription, at time.Time) {
	if info.ChannelId <= 0 || at.IsZero() {
		return
	}
	index := 0
	if info.ChannelIsMultiKey {
		index = info.ChannelMultiKeyIndex
	}
	reading := AccountReading(account, at, model.NovelAIReadingByRelay)
	state := model.NovelAIV5State(&reading)
	now := time.Now()
	readingsMu.Lock()
	channel := channelReadingsOf(info.ChannelId)
	last, seen := channel.fetchedAt[index]
	if seen && (at.Before(last) || at.Equal(last) && channel.states[index] == state) {
		readingsMu.Unlock()
		return
	}
	channel.pending[index] = model.NovelAIReadingUpdate{Index: index, Key: info.ApiKey, Reading: reading}
	channel.fetchedAt[index] = at
	changed := channel.states[index] != state
	channel.states[index] = state
	var due []model.NovelAIReadingUpdate
	if changed || now.Sub(channel.written) >= readingPersistInterval {
		due = channel.drain(now)
	}
	readingsMu.Unlock()
	startReadingsLoop()
	if len(due) > 0 {
		recordReadings(info.ChannelId, due)
	}
}

// noteKeyRefusal hands at once that NovelAI charged a V5 image the attempt's
// key's read showed free: the standing read, which noteAccountRefusal marked
// used up, or a mark for the stored reading when no read stands.
func noteKeyRefusal(info *relaycommon.RelayInfo) {
	if info.ChannelId <= 0 {
		return
	}
	index := 0
	if info.ChannelIsMultiKey {
		index = info.ChannelMultiKeyIndex
	}
	now := time.Now()
	update := model.NovelAIReadingUpdate{Index: index, Key: info.ApiKey, Refused: true}
	read, standing := standingRead(info.ApiKey)
	if standing && read.subscription != nil && !read.at.IsZero() {
		reading := AccountReading(read.subscription, read.at, model.NovelAIReadingByRefusal)
		reading.RefusedAt = now.Unix()
		update = model.NovelAIReadingUpdate{Index: index, Key: info.ApiKey, Reading: reading}
	}
	readingsMu.Lock()
	channel := channelReadingsOf(info.ChannelId)
	channel.pending[index] = update
	if standing {
		channel.fetchedAt[index] = read.at
	}
	channel.states[index] = model.NovelAIV5UsedUp
	due := channel.drain(now)
	readingsMu.Unlock()
	startReadingsLoop()
	recordReadings(info.ChannelId, due)
}

// channelReadingsOf is the node's readings of a channel; readingsMu is held.
func channelReadingsOf(channelID int) *channelReadings {
	channel, ok := readingsByChannel[channelID]
	if !ok {
		channel = &channelReadings{pending: map[int]model.NovelAIReadingUpdate{}, fetchedAt: map[int]time.Time{}, states: map[int]string{}}
		readingsByChannel[channelID] = channel
	}
	return channel
}

// drain takes the readings waiting to be written; readingsMu is held.
func (c *channelReadings) drain(now time.Time) []model.NovelAIReadingUpdate {
	updates := make([]model.NovelAIReadingUpdate, 0, len(c.pending))
	for _, update := range c.pending {
		updates = append(updates, update)
	}
	clear(c.pending)
	c.written = now
	return updates
}

// startReadingsLoop starts, once, the loop that writes the readings left
// waiting. It runs for the life of the process, so it is not a gopool task,
// whose pool the shutdown and the tests wait to drain.
func startReadingsLoop() {
	readingsLoop.Do(func() {
		go func() {
			ticker := time.NewTicker(readingFlushTick)
			defer ticker.Stop()
			for now := range ticker.C {
				flushStaleReadings(now)
			}
		}()
	})
}

// flushStaleReadings writes the readings of each channel last written
// readingPersistInterval before now or earlier, and forgets channels without
// traffic for readingForgetAfter.
func flushStaleReadings(now time.Time) {
	due := map[int][]model.NovelAIReadingUpdate{}
	readingsMu.Lock()
	for channelID, channel := range readingsByChannel {
		switch {
		case len(channel.pending) > 0 && now.Sub(channel.written) >= readingPersistInterval:
			due[channelID] = channel.drain(now)
		case len(channel.pending) == 0 && now.Sub(channel.written) >= readingForgetAfter:
			delete(readingsByChannel, channelID)
		}
	}
	readingsMu.Unlock()
	for channelID, updates := range due {
		recordReadings(channelID, updates)
	}
}
