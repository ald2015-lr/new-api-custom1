package controller

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay/channel/novelai"
	"github.com/QuantumNous/new-api/service"

	"github.com/gin-gonic/gin"
	"golang.org/x/sync/singleflight"
)

// The NovelAI account reads of the web console: a balance update of a
// NovelAI channel reads its keys (/user/subscription, which spends no
// Anlas) and stores each reading for the console (model.NovelAIKeyReading),
// and the channel list finds the keys whose V5 allowance needs attention.

// novelAIReadPlan is how a run reads a channel's keys: which keys, how many
// at once, how long each may take, and when it stops starting new reads.
type novelAIReadPlan struct {
	enabledOnly bool
	// skipReadWithin skips a key read that recently, by any node or source.
	skipReadWithin time.Duration
	concurrency    int
	keyTimeout     time.Duration
	// startDeadline is when, after the run starts, no new read starts; 0
	// for none.
	startDeadline time.Duration
	// pause is the wait between two reads of a worker.
	pause time.Duration
}

var (
	// novelAIManualPlan reads every key of a channel an administrator
	// updates: two at a time, within about 30 seconds in all, which keeps a
	// reverse proxy's usual 60-second timeout away.
	novelAIManualPlan = novelAIReadPlan{concurrency: 2, keyTimeout: 10 * time.Second, startDeadline: 20 * time.Second, pause: 250 * time.Millisecond}
	// novelAIRunPlan reads the enabled keys of a channel in an update of all
	// balances, one after another.
	novelAIRunPlan = novelAIReadPlan{enabledOnly: true, skipReadWithin: 5 * time.Minute, concurrency: 1, keyTimeout: 15 * time.Second, pause: time.Second}
	// novelAIReadSlots bounds the account reads of balance updates on this
	// node, by hand and scheduled together.
	novelAIReadSlots = make(chan struct{}, 4)
	// novelAIBalanceFlights lets one manual update of a channel run at a
	// time; another one at once gets its result.
	novelAIBalanceFlights singleflight.Group
)

// novelAIReadOutcome is what a run of account reads did.
type novelAIReadOutcome struct {
	total, read, failed, skipped int
	// firstErr is the first failed read; noAnlas tells a single key read
	// without Anlas.
	firstErr error
	noAnlas  bool
	write    model.NovelAIAccountWrite
}

// readNovelAIKeys reads the keys of a NovelAI channel by plan, the enabled
// keys first and each group from the oldest reading, and stores the readings
// and failures in one write. The keys and readings are read from the
// database, so a recent reading of another node counts.
func readNovelAIKeys(ctx context.Context, channelID int, plan novelAIReadPlan) (novelAIReadOutcome, error) {
	var outcome novelAIReadOutcome
	channel, err := model.GetChannelById(channelID, true)
	if err != nil {
		return outcome, err
	}
	keys := []string{strings.TrimSpace(channel.Key)}
	if channel.ChannelInfo.IsMultiKey {
		keys = channel.GetKeys()
	}
	enabled := func(index int) bool {
		if !channel.ChannelInfo.IsMultiKey {
			return true
		}
		status, ok := channel.ChannelInfo.MultiKeyStatusList[index]
		return !ok || status == common.ChannelStatusEnabled
	}
	stored := channel.GetNovelAIAccount().Keys
	readAt := func(index int) int64 { return stored[strconv.Itoa(index)].ReadAt }
	now := time.Now()
	var queue []int
	for index := range keys {
		if plan.enabledOnly && !enabled(index) {
			continue
		}
		outcome.total++
		if plan.skipReadWithin > 0 && readAt(index) > now.Add(-plan.skipReadWithin).Unix() {
			outcome.skipped++
			continue
		}
		queue = append(queue, index)
	}
	slices.SortStableFunc(queue, func(a, b int) int {
		if enabled(a) != enabled(b) {
			if enabled(a) {
				return -1
			}
			return 1
		}
		return cmp.Compare(readAt(a), readAt(b))
	})

	var mu sync.Mutex
	updates := make([]model.NovelAIReadingUpdate, 0, len(queue))
	next := 0
	var workers sync.WaitGroup
	for range max(1, plan.concurrency) {
		workers.Go(func() {
			for first := true; ; first = false {
				mu.Lock()
				left := next < len(queue)
				mu.Unlock()
				if !left {
					return
				}
				if !first && plan.pause > 0 {
					select {
					case <-ctx.Done():
						return
					case <-time.After(plan.pause):
					}
				}
				mu.Lock()
				if next >= len(queue) || ctx.Err() != nil || plan.startDeadline > 0 && time.Since(now) >= plan.startDeadline {
					mu.Unlock()
					return
				}
				index := queue[next]
				next++
				mu.Unlock()
				update := readNovelAIKey(ctx, channel, index, strings.TrimSpace(keys[index]), plan.keyTimeout)
				mu.Lock()
				updates = append(updates, update.update)
				if update.err != nil {
					outcome.failed++
					if outcome.firstErr == nil {
						outcome.firstErr = update.err
					}
				} else {
					outcome.read++
					outcome.noAnlas = update.update.Reading.Anlas == nil
				}
				mu.Unlock()
			}
		})
	}
	workers.Wait()
	outcome.skipped += len(queue) - next
	if len(updates) == 0 {
		return outcome, nil
	}
	outcome.write, err = service.RecordNovelAIReadings(channel.Id, updates)
	return outcome, err
}

// novelAIKeyRead is one key's read in a run.
type novelAIKeyRead struct {
	update model.NovelAIReadingUpdate
	err    error
}

// readNovelAIKey reads one key's account within timeout and a free read slot
// of this node. A failure is stored without the key.
func readNovelAIKey(ctx context.Context, channel *model.Channel, index int, key string, timeout time.Duration) novelAIKeyRead {
	update := model.NovelAIReadingUpdate{Index: index, Key: key}
	select {
	case novelAIReadSlots <- struct{}{}:
	case <-ctx.Done():
		return novelAIKeyRead{update: novelAIFailure(update, ctx.Err(), key), err: ctx.Err()}
	}
	readCtx, cancel := context.WithTimeout(ctx, timeout)
	subscription, apiErr := novelai.FetchSubscription(readCtx, channel.GetBaseURL(), key, channel.GetSetting(), channel.GetHeaderOverride())
	cancel()
	<-novelAIReadSlots
	if apiErr != nil {
		return novelAIKeyRead{update: novelAIFailure(update, apiErr, key), err: apiErr}
	}
	if subscription.Anlas != nil {
		// Enough Anlas lift what a 402 set on the key: the HD cooldown and
		// the free fallback's out-of-Anlas mark.
		novelai.NoteAnlas(key, *subscription.Anlas)
	}
	update.Reading = novelai.AccountReading(subscription, time.Now(), model.NovelAIReadingByBalance)
	return novelAIKeyRead{update: update}
}

// novelAIFailure is a failed read of update's key for the console, its
// message without the key: the English text and, for a message of the locale
// files, its key and params for the console to translate.
func novelAIFailure(update model.NovelAIReadingUpdate, err error, key string) model.NovelAIReadingUpdate {
	update.Reading = model.NovelAIKeyReading{Error: balanceErrorText(err, key), ErrorAt: time.Now().Unix()}
	var message *common.Message
	if !errors.As(err, &message) {
		return update
	}
	params := make(map[string]any, len(message.Params))
	for name, value := range message.Params {
		if text, ok := value.(string); ok {
			value = balanceErrorText(errors.New(text), key)
		}
		params[name] = value
	}
	update.Reading.ErrorKey, update.Reading.ErrorParams = message.Key, params
	return update
}

// updateNovelAIBalance reads a NovelAI channel's keys by plan and returns the
// stored balance: the Anlas of its enabled keys. It fails when no key could
// be read, and, as it always did, when a single key's account names no Anlas
// (its reading is stored all the same).
func updateNovelAIBalance(ctx context.Context, channel *model.Channel, plan novelAIReadPlan) (channelBalanceResult, novelAIReadOutcome, error) {
	outcome, err := readNovelAIKeys(ctx, channel.Id, plan)
	if err != nil {
		return channelBalanceResult{}, outcome, err
	}
	if outcome.read == 0 && outcome.firstErr != nil {
		return channelBalanceResult{}, outcome, outcome.firstErr
	}
	if !channel.ChannelInfo.IsMultiKey && outcome.read == 1 && outcome.noAnlas {
		return channelBalanceResult{}, outcome, common.NewMessage("NovelAI account response carries no valid Anlas balance")
	}
	stored, err := model.GetChannelById(channel.Id, false)
	if err != nil {
		return channelBalanceResult{}, outcome, err
	}
	return channelBalanceResult{Balance: stored.Balance, Detail: stored.GetBalanceDetail()}, outcome, nil
}

// novelAIBalanceAnswer is the answer of a manual balance update of a NovelAI
// channel.
type novelAIBalanceAnswer struct {
	result  channelBalanceResult
	outcome novelAIReadOutcome
}

// respondNovelAIBalance answers GET /api/channel/update_balance/:id for a
// NovelAI channel: every key read (novelAIManualPlan), one update of the
// channel at a time.
func respondNovelAIBalance(c *gin.Context, channel *model.Channel) {
	value, err, _ := novelAIBalanceFlights.Do(strconv.Itoa(channel.Id), func() (any, error) {
		result, outcome, err := updateNovelAIBalance(context.Background(), channel, novelAIManualPlan)
		return novelAIBalanceAnswer{result: result, outcome: outcome}, err
	})
	if err != nil {
		common.ApiError(c, err)
		return
	}
	answer := value.(novelAIBalanceAnswer)
	summary := answer.outcome.write.Summary
	c.JSON(http.StatusOK, gin.H{
		"success":         true,
		"message":         "",
		"balance":         answer.result.Balance,
		"balance_detail":  answer.result.Detail,
		"novelai_account": summary,
		"keys_total":      answer.outcome.total,
		"keys_read":       answer.outcome.read,
		"keys_failed":     answer.outcome.failed,
		"keys_skipped":    answer.outcome.skipped,
	})
}

// recordNovelAIChannelTest stores what a channel test read of the tested
// key's account, or why the read failed.
func recordNovelAIChannelTest(c *gin.Context, channel *model.Channel, key string, subscription *novelai.Subscription, readErr error) {
	index := 0
	if channel.ChannelInfo.IsMultiKey {
		index = common.GetContextKeyInt(c, constant.ContextKeyChannelMultiKeyIndex)
	}
	update := model.NovelAIReadingUpdate{Index: index, Key: key}
	if readErr != nil {
		update = novelAIFailure(update, readErr, key)
	} else {
		update.Reading = novelai.AccountReading(subscription, time.Now(), model.NovelAIReadingByTest)
	}
	_, _ = service.RecordNovelAIReadings(channel.Id, []model.NovelAIReadingUpdate{update})
}

// novelAIV5Filters are the values of the novelai_v5 list parameter.
var novelAIV5Filters = map[string]bool{"attention": true, model.NovelAIV5UsedUp: true, model.NovelAIV5Low: true,
	model.NovelAIV5Inactive: true, model.NovelAIV5ReadFailed: true}

// novelAIV5Matches tells a channel summary the filter keeps: one of its
// enabled keys is used up, low or inactive, or its last read failed (any of
// them for attention).
func novelAIV5Matches(summary *model.NovelAIAccountSummary, filter string) bool {
	if summary == nil {
		return false
	}
	switch filter {
	case model.NovelAIV5UsedUp:
		return summary.KeysUsedUp > 0
	case model.NovelAIV5Low:
		return summary.KeysLow > 0
	case model.NovelAIV5Inactive:
		return summary.KeysInactive > 0
	case model.NovelAIV5ReadFailed:
		return summary.KeysReadFailed > 0
	}
	return summary.KeysUsedUp+summary.KeysLow+summary.KeysInactive+summary.KeysReadFailed > 0
}

// compareNovelAIUrgency orders channels by how urgently their keys need
// attention: the worst state, more keys used up or inactive, the sooner
// refill, the least allowance left, then the id.
func compareNovelAIUrgency(a, b *model.Channel) int {
	x, y := a.NovelAIAccount, b.NovelAIAccount
	if order := cmp.Compare(model.NovelAIV5StateRank(y.State), model.NovelAIV5StateRank(x.State)); order != 0 {
		return order
	}
	if order := cmp.Compare(y.KeysUsedUp+y.KeysInactive, x.KeysUsedUp+x.KeysInactive); order != 0 {
		return order
	}
	if x.RecoverAt != y.RecoverAt {
		switch {
		case x.RecoverAt == 0:
			return 1
		case y.RecoverAt == 0:
			return -1
		}
		return cmp.Compare(x.RecoverAt, y.RecoverAt)
	}
	if (x.LeastLeft == nil) != (y.LeastLeft == nil) {
		if x.LeastLeft == nil {
			return 1
		}
		return -1
	}
	if x.LeastLeft != nil {
		if order := cmp.Compare(*x.LeastLeft, *y.LeastLeft); order != 0 {
			return order
		}
	}
	return cmp.Compare(a.Id, b.Id)
}

// respondNovelAIAttention answers the channel list and search with
// novelai_v5: the enabled NovelAI channels whose enabled keys match filter,
// by urgency unless sort_by is given, a page of them, and type_counts as the
// list without the filter has them. search reads the search's keyword and
// model; tag mode lists the channels without grouping.
func respondNovelAIAttention(c *gin.Context, filter string, search bool) {
	idSort, _ := strconv.ParseBool(c.Query("id_sort"))
	sortOptions := model.NewChannelSortOptions(c.Query("sort_by"), c.Query("sort_order"), idSort)
	statusFilter := parseStatusFilter(c.Query("status"))
	var channels []*model.Channel
	typeCounts := map[int64]int64{}
	if search {
		found, err := model.SearchChannels(c.Query("keyword"), c.Query("group"), c.Query("model"), idSort, sortOptions)
		if err != nil {
			common.ApiError(c, err)
			return
		}
		for _, channel := range found {
			if statusFilter == common.ChannelStatusEnabled && channel.Status != common.ChannelStatusEnabled || statusFilter == 0 && channel.Status == common.ChannelStatusEnabled {
				continue
			}
			typeCounts[int64(channel.Type)]++
			if channel.Type == constant.ChannelTypeNovelAI && channel.Status == common.ChannelStatusEnabled {
				channels = append(channels, channel)
			}
		}
	} else {
		group := model.NormalizeChannelGroupFilter(c.Query("group"))
		var counts []struct {
			Type  int64
			Count int64
		}
		if err := buildChannelListQuery(group, statusFilter, -1).Select("type, count(*) as count").Group("type").Find(&counts).Error; err != nil {
			common.SysError(common.LogText("failed to count channel types: %s", err.Error()))
			common.ApiErrorT(c, "Failed to count channel types. Please try again later")
			return
		}
		for _, count := range counts {
			typeCounts[count.Type] = count.Count
		}
		if statusFilter != 0 {
			query := buildChannelListQuery(group, common.ChannelStatusEnabled, constant.ChannelTypeNovelAI)
			if err := sortOptions.Apply(query).Omit("key").Find(&channels).Error; err != nil {
				common.SysError(common.LogText("failed to get channels: %s", err.Error()))
				common.ApiErrorT(c, "Failed to fetch channels. Please try again later")
				return
			}
		}
	}
	matched := make([]*model.Channel, 0, len(channels))
	for _, channel := range channels {
		clearChannelInfo(channel)
		if novelAIV5Matches(channel.NovelAIAccount, filter) {
			matched = append(matched, channel)
		}
	}
	if c.Query("sort_by") == "" {
		slices.SortStableFunc(matched, compareNovelAIUrgency)
	}
	// GetPageQuery keeps a negative page or page size; like the plain search,
	// a page below 1 is the first and a size below 1 the default.
	pageInfo := common.GetPageQuery(c)
	page, pageSize := max(pageInfo.GetPage(), 1), pageInfo.GetPageSize()
	if pageSize < 1 {
		pageSize = common.ItemsPerPage
	}
	start := min((page-1)*pageSize, len(matched))
	end := min(start+pageSize, len(matched))
	common.ApiSuccess(c, gin.H{
		"items":       matched[start:end],
		"total":       len(matched),
		"page":        page,
		"page_size":   pageSize,
		"type_counts": typeCounts,
	})
}

// novelAIUsage counts the enabled keys of the enabled NovelAI channels by
// their effective state, for the channels page's banner. A channel counts in
// each state one of its keys is in.
type novelAIUsage struct {
	Channels           int                     `json:"channels"`
	Keys               int                     `json:"keys"`
	UsedUpChannels     int                     `json:"used_up_channels"`
	UsedUpKeys         int                     `json:"used_up_keys"`
	LowChannels        int                     `json:"low_channels"`
	LowKeys            int                     `json:"low_keys"`
	InactiveChannels   int                     `json:"inactive_channels"`
	InactiveKeys       int                     `json:"inactive_keys"`
	UnknownKeys        int                     `json:"unknown_keys"`
	ReadFailedChannels int                     `json:"read_failed_channels"`
	ReadFailedKeys     int                     `json:"read_failed_keys"`
	UnreadKeys         int                     `json:"unread_keys"`
	AnlasLowKeys       int                     `json:"anlas_low_keys"`
	StaleAttentionKeys int                     `json:"stale_attention_keys"`
	RecoverAt          int64                   `json:"recover_at,omitempty"`
	LatestReadAt       int64                   `json:"latest_read_at,omitempty"`
	Thresholds         model.NovelAIThresholds `json:"thresholds"`
}

// GetNovelAIUsage answers GET /api/channel/novelai_usage.
func GetNovelAIUsage(c *gin.Context) {
	var channels []*model.Channel
	if err := model.DB.Select("id", "name", "status", "type", "other_info", "channel_info").
		Where("type = ? AND status = ?", constant.ChannelTypeNovelAI, common.ChannelStatusEnabled).Find(&channels).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	usage := novelAIUsage{Thresholds: model.CurrentNovelAIThresholds()}
	now := time.Now()
	for _, channel := range channels {
		channel.ShowNovelAIAccount(now)
		summary := channel.NovelAIAccount
		if summary == nil {
			continue
		}
		usage.Channels++
		usage.Keys += summary.KeysEnabled
		usage.UsedUpKeys += summary.KeysUsedUp
		usage.LowKeys += summary.KeysLow
		usage.InactiveKeys += summary.KeysInactive
		usage.UnknownKeys += summary.KeysUnknown
		usage.ReadFailedKeys += summary.KeysReadFailed
		usage.ReadFailedChannels += min(summary.KeysReadFailed, 1)
		usage.UnreadKeys += summary.KeysUnread
		usage.AnlasLowKeys += summary.KeysAnlasLow
		usage.StaleAttentionKeys += summary.KeysStaleAttention
		usage.UsedUpChannels += min(summary.KeysUsedUp, 1)
		usage.LowChannels += min(summary.KeysLow, 1)
		usage.InactiveChannels += min(summary.KeysInactive, 1)
		if summary.RecoverAt > 0 && (usage.RecoverAt == 0 || summary.RecoverAt < usage.RecoverAt) {
			usage.RecoverAt = summary.RecoverAt
		}
		usage.LatestReadAt = max(usage.LatestReadAt, summary.LatestReadAt)
	}
	common.ApiSuccess(c, usage)
}

// GetNovelAIAccount answers GET /api/channel/:id/novelai_account: every key
// of a NovelAI channel by its number, without the keys.
func GetNovelAIAccount(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	channel, err := model.GetChannelById(id, false)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, model.NovelAIAccountDetailOf(channel, time.Now()))
}

// updateNovelAIBalanceInRun reads the enabled keys of a NovelAI channel in an
// update of all balances (novelAIRunPlan); each key's failure is stored with
// its reading. A balance of 0 Anlas disables nothing: the subscription still
// generates what it covers.
func updateNovelAIBalanceInRun(ctx context.Context, channel *model.Channel) {
	_, _, _ = updateNovelAIBalance(ctx, channel, novelAIRunPlan)
}
