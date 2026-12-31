package model

import (
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
)

// channelNovelAIAccountKey is the other_info member that keeps the last
// reading of each key's NovelAI account, for the web console only: the relay
// prices and picks keys by its own reads in memory.
const channelNovelAIAccountKey = "novelai_account"

const (
	// NovelAIOpusTier is the tier of NovelAI's Opus subscription, the only
	// one with a V5 allowance.
	NovelAIOpusTier = 3
	// NovelAIV5FreeMarginPercent is how much of the V5 allowance (percent
	// plus purchased percent) must be left for a V5 image to be free: NovelAI
	// shows whole percents and one image can take the rest. The relay
	// prices V5 images by the same rule.
	NovelAIV5FreeMarginPercent = 2
	// NovelAIV5LowPercent is the allowance left below which a key counts as
	// low.
	NovelAIV5LowPercent = 10
	// NovelAIAnlasLowBelow is what one V5 image at the basic size costs when
	// it is paid with Anlas; a key with fewer Anlas counts as low on Anlas.
	// A relay test pins it to the relay's price.
	NovelAIAnlasLowBelow = 30
	// NovelAIReadingStaleAfter is the age past which a reading of a key that
	// needs attention is flagged as possibly out of date.
	NovelAIReadingStaleAfter = 6 * time.Hour
	// novelAINoticeGap is the least time between two notices of the same
	// kind for the same key.
	novelAINoticeGap = 6 * time.Hour
)

// The V5 states of a key, from its reading (NovelAIV5State).
const (
	NovelAIV5Available = "available"
	NovelAIV5Low       = "low"
	NovelAIV5UsedUp    = "used_up"
	// NovelAIV5Inactive is a subscription that is not active, whatever its
	// tier: every image spends Anlas.
	NovelAIV5Inactive = "inactive"
	// NovelAIV5Unknown is an active Opus subscription read without its
	// usage: the relay prices V5 images by their Anlas.
	NovelAIV5Unknown = "unknown"
	// NovelAIV5None is an active subscription below Opus: V5 images always
	// spend Anlas.
	NovelAIV5None = "none"
	// NovelAIV5ReadFailed is a key never read whose last read failed, such
	// as one NovelAI refuses (401): nothing is known of its account.
	NovelAIV5ReadFailed = "read_failed"
	// NovelAIV5Unread is a key without a reading or a failed read.
	NovelAIV5Unread = "unread"
)

// The sources of a reading.
const (
	NovelAIReadingByRelay   = "relay"
	NovelAIReadingByRefusal = "refusal"
	NovelAIReadingByTest    = "test"
	NovelAIReadingByBalance = "balance"
)

// NovelAIUsageReading is the V5 allowance of a reading: usage.percent,
// usage.purchasedPercent, usage.isNegative and usage.timeUntilNextPercent.
type NovelAIUsageReading struct {
	Percent           float64 `json:"percent"`
	PurchasedPercent  float64 `json:"purchased_percent"`
	Negative          bool    `json:"negative"`
	SecondsPerPercent float64 `json:"seconds_per_percent,omitempty"`
}

// NovelAIKeyReading is the last reading of one key's NovelAI account, as
// NovelAI answered it; the state is derived when it is shown. It holds
// nothing derived from the key.
type NovelAIKeyReading struct {
	// ReadAt is when the account was fetched; 0 while only a failure is
	// known.
	ReadAt         int64                `json:"read_at"`
	Source         string               `json:"source,omitempty"`
	Tier           int64                `json:"tier"`
	Active         bool                 `json:"active"`
	GracePeriod    bool                 `json:"grace_period,omitempty"`
	ExpiresAt      int64                `json:"expires_at,omitempty"`
	Anlas          *int64               `json:"anlas,omitempty"`
	AnlasFixed     *int64               `json:"anlas_fixed,omitempty"`
	AnlasPurchased *int64               `json:"anlas_purchased,omitempty"`
	Usage          *NovelAIUsageReading `json:"usage,omitempty"`
	// RecoverAt is when V5 images are expected to be free again, 0 when
	// unknown.
	RecoverAt int64 `json:"recover_at,omitempty"`
	// RefusedAt is when NovelAI charged a V5 image this reading showed free.
	RefusedAt int64 `json:"refused_at,omitempty"`

	// The alert episodes, never shown.
	UsedUpSince        int64 `json:"used_up_since,omitempty"`
	UsedUpNotifiedAt   int64 `json:"used_up_notified_at,omitempty"`
	InactiveSince      int64 `json:"inactive_since,omitempty"`
	InactiveNotifiedAt int64 `json:"inactive_notified_at,omitempty"`

	// Error is the last failed read in English, without the key, while no
	// later reading is stored (UpdateChannelNovelAIAccount orders them);
	// ErrorKey and ErrorParams are the same message for the console to
	// translate, when it is one of the locale files.
	Error       string         `json:"error,omitempty"`
	ErrorAt     int64          `json:"error_at,omitempty"`
	ErrorKey    string         `json:"error_key,omitempty"`
	ErrorParams map[string]any `json:"error_params,omitempty"`
}

// ChannelNovelAIAccount is the other_info member novelai_account: the last
// reading of each key by its 0-based index ("0" for a single-key channel).
// KeysChangedAt moves whenever the keys change, so that a reading taken
// against the old keys can no longer be written over the new ones.
type ChannelNovelAIAccount struct {
	Keys          map[string]NovelAIKeyReading `json:"keys"`
	KeysChangedAt int64                        `json:"keys_changed_at,omitempty"`
}

// NovelAIV5State classifies a reading; it is the one place that does.
// used_up is the relay's rule for V5 images that are not free.
func NovelAIV5State(r *NovelAIKeyReading) string {
	switch {
	case r != nil && r.ReadAt == 0 && r.Error != "":
		return NovelAIV5ReadFailed
	case r == nil || r.ReadAt == 0:
		return NovelAIV5Unread
	case !r.Active:
		return NovelAIV5Inactive
	case r.Tier != NovelAIOpusTier:
		return NovelAIV5None
	case r.Usage == nil:
		return NovelAIV5Unknown
	case r.Usage.Negative || r.Usage.Percent+r.Usage.PurchasedPercent < NovelAIV5FreeMarginPercent:
		return NovelAIV5UsedUp
	case r.Usage.Percent+r.Usage.PurchasedPercent < NovelAIV5LowPercent:
		return NovelAIV5Low
	}
	return NovelAIV5Available
}

// novelAIEffectiveState is the state the console shows: a used-up key whose
// expected refill time has passed reads as low, estimated.
func novelAIEffectiveState(r *NovelAIKeyReading, now time.Time) (state string, estimated bool) {
	state = NovelAIV5State(r)
	if state == NovelAIV5UsedUp && r.RecoverAt > 0 && now.Unix() >= r.RecoverAt {
		return NovelAIV5Low, true
	}
	return state, false
}

// novelAIStateRanks orders the states from the most urgent down.
var novelAIStateRanks = map[string]int{
	NovelAIV5Inactive:   7,
	NovelAIV5UsedUp:     6,
	NovelAIV5Low:        5,
	NovelAIV5ReadFailed: 4,
	NovelAIV5Unknown:    3,
	NovelAIV5Unread:     2,
	NovelAIV5Available:  1,
	NovelAIV5None:       0,
}

// NovelAIV5StateRank is how urgent a state is, higher first.
func NovelAIV5StateRank(state string) int {
	return novelAIStateRanks[state]
}

// novelAIAttention tells the states that need the owner's attention.
func novelAIAttention(state string) bool {
	switch state {
	case NovelAIV5UsedUp, NovelAIV5Low, NovelAIV5Inactive, NovelAIV5Unknown:
		return true
	}
	return false
}

// GetNovelAIAccount returns the stored readings of the channel's keys.
func (channel *Channel) GetNovelAIAccount() ChannelNovelAIAccount {
	account := ChannelNovelAIAccount{Keys: map[string]NovelAIKeyReading{}}
	if channel.OtherInfo == "" {
		return account
	}
	var holder struct {
		Account *ChannelNovelAIAccount `json:"novelai_account"`
	}
	if common.UnmarshalJsonStr(channel.OtherInfo, &holder) != nil || holder.Account == nil {
		return account
	}
	if holder.Account.Keys != nil {
		account.Keys = holder.Account.Keys
	}
	account.KeysChangedAt = holder.Account.KeysChangedAt
	return account
}

// novelAIKeys is the trimmed keys of a NovelAI channel by index: the lines of
// a multi-key channel, the key of a single-key one.
func novelAIKeys(channel *Channel) []string {
	if !channel.ChannelInfo.IsMultiKey {
		return []string{strings.TrimSpace(channel.Key)}
	}
	keys := channel.GetKeys()
	trimmed := make([]string, len(keys))
	for i, key := range keys {
		trimmed[i] = strings.TrimSpace(key)
	}
	return trimmed
}

// novelAIKeyEnabled tells an enabled key by the channel's key status list: a
// single-key channel's key always is, a multi-key channel's unless the list
// marks it otherwise.
func novelAIKeyEnabled(channel *Channel, index int) bool {
	if !channel.ChannelInfo.IsMultiKey {
		return true
	}
	status, ok := channel.ChannelInfo.MultiKeyStatusList[index]
	return !ok || status == common.ChannelStatusEnabled
}

// novelAIKeyCount is how many keys the channel has by its channel_info, which
// lists read without the key still carry.
func novelAIKeyCount(channel *Channel) int {
	if !channel.ChannelInfo.IsMultiKey {
		return 1
	}
	return channel.ChannelInfo.MultiKeySize
}

// NovelAIReadingUpdate is one key's news for UpdateChannelNovelAIAccount.
type NovelAIReadingUpdate struct {
	Index int
	// Key is the key the reading was taken with; it is compared with the
	// stored key at Index and never stored.
	Key string
	// Reading is a reading (ReadAt > 0) or a failure (ReadAt 0 with Error).
	Reading NovelAIKeyReading
	// Refused tells a 402 that showed the V5 allowance used up: the stored
	// reading is marked so.
	Refused bool
}

// NovelAIAccountWrite is what UpdateChannelNovelAIAccount wrote.
type NovelAIAccountWrite struct {
	Written bool
	// CrossedUsedUp are the enabled keys of an enabled channel that entered
	// used_up with this write and are due a notice; CrossedInactive likewise
	// for a subscription that stopped being active.
	CrossedUsedUp   []int
	CrossedInactive []int
	Name            string
	Summary         NovelAIAccountSummary
}

// UpdateChannelNovelAIAccount merges updates into the stored readings of a
// NovelAI channel's keys and writes them with the balance (the Anlas of the
// enabled keys), through UpdateChannelOtherInfo so that other writers on any
// node lose nothing. An update whose key is no longer the one at its index is
// dropped, readings past the keys are pruned, an older reading never replaces
// a newer one, and a failure only notes its error. Readings and failures are
// ordered by when they were taken, whatever order they come in: a failure
// older than the stored reading is dropped, and a reading clears the stored
// failure only when it is not older than it (an older one still replaces an
// older reading); within the same second the one written last wins. With no
// updates it prunes and recomputes the balance. Another channel type is not
// written.
func UpdateChannelNovelAIAccount(channelID int, updates []NovelAIReadingUpdate, now time.Time) (NovelAIAccountWrite, error) {
	var write NovelAIAccountWrite
	written, err := UpdateChannelOtherInfo(channelID, func(stored *Channel) (map[string]any, error) {
		write = NovelAIAccountWrite{Name: stored.Name}
		if stored.Type != constant.ChannelTypeNovelAI {
			return nil, nil
		}
		account := stored.GetNovelAIAccount()
		keys := novelAIKeys(stored)
		changed := false
		for index := range account.Keys {
			if i, err := strconv.Atoi(index); err != nil || i < 0 || i >= len(keys) {
				delete(account.Keys, index)
				changed = true
			}
		}
		// readOK tells a reading stored without a newer failure of its key,
		// which also clears the balance's error.
		readOK, anlasRead, failure := false, false, ""
		for _, update := range updates {
			if update.Index < 0 || update.Index >= len(keys) || keys[update.Index] != strings.TrimSpace(update.Key) {
				continue
			}
			index := strconv.Itoa(update.Index)
			old, had := account.Keys[index]
			next := old
			switch {
			case update.Refused:
				if !had || old.ReadAt == 0 || old.Usage == nil {
					continue
				}
				usage := *old.Usage
				usage.Negative = true
				next.Usage, next.RefusedAt, next.Source, next.RecoverAt = &usage, now.Unix(), NovelAIReadingByRefusal, 0
			case update.Reading.ReadAt > 0:
				if had && (update.Reading.ReadAt < old.ReadAt ||
					// A copy of the fetch a 402 marked carries nothing newer.
					update.Reading.ReadAt == old.ReadAt && old.RefusedAt > 0 && update.Reading.RefusedAt == 0) {
					continue
				}
				next = update.Reading
				next.UsedUpSince, next.UsedUpNotifiedAt = old.UsedUpSince, old.UsedUpNotifiedAt
				next.InactiveSince, next.InactiveNotifiedAt = old.InactiveSince, old.InactiveNotifiedAt
				next.Error, next.ErrorAt, next.ErrorKey, next.ErrorParams = "", 0, "", nil
				if old.Error != "" && update.Reading.ReadAt < old.ErrorAt {
					// Fetched before the stored failure (a relay reading
					// that waited in its buffer): it shows, and the failure
					// after it stands.
					next.Error, next.ErrorAt, next.ErrorKey, next.ErrorParams = old.Error, old.ErrorAt, old.ErrorKey, old.ErrorParams
				} else {
					readOK = true
				}
				anlasRead = anlasRead || next.Anlas != nil
			default:
				// A failure older than the stored reading (one a balance
				// update collected before a reading written at once) says
				// nothing of the key now.
				if update.Reading.Error == "" || had && (update.Reading.ErrorAt <= old.ErrorAt || update.Reading.ErrorAt < old.ReadAt) {
					continue
				}
				next.Error, next.ErrorAt = update.Reading.Error, update.Reading.ErrorAt
				next.ErrorKey, next.ErrorParams = update.Reading.ErrorKey, update.Reading.ErrorParams
				if failure == "" {
					failure = update.Reading.Error
				}
				account.Keys[index], changed = next, true
				continue
			}
			notify := stored.Status == common.ChannelStatusEnabled && novelAIKeyEnabled(stored, update.Index)
			usedUp, inactive := noteNovelAIEpisodes(&next, notify, now)
			if usedUp {
				write.CrossedUsedUp = append(write.CrossedUsedUp, update.Index)
			}
			if inactive {
				write.CrossedInactive = append(write.CrossedInactive, update.Index)
			}
			account.Keys[index], changed = next, true
		}

		balance := stored.Balance
		info := stored.GetOtherInfo()
		info[channelNovelAIAccountKey] = account
		columns := map[string]any{}
		var sum int64
		known := false
		for i := range keys {
			reading, ok := account.Keys[strconv.Itoa(i)]
			if !ok || reading.ReadAt == 0 || reading.Anlas == nil || !novelAIKeyEnabled(stored, i) {
				continue
			}
			sum, known = saturatingAdd(sum, *reading.Anlas), true
		}
		detail := stored.GetBalanceDetail()
		if known {
			amount := float64(sum)
			columns["balance"] = amount
			if detail == nil || readOK {
				detail = &ChannelBalanceDetail{}
			}
			detail.BalanceResult = jsplugin.BalanceResult{Amount: &amount, Currency: "Anlas", Windows: []jsplugin.BalanceWindow{}}
			detail.Keys = nil
			if anlasRead {
				columns["balance_updated_time"] = now.Unix()
			}
		}
		if !readOK && failure != "" && detail != nil {
			detail.Error = failure
		}
		if detail != nil {
			if detail.Windows == nil {
				detail.Windows = []jsplugin.BalanceWindow{}
			}
			info[channelBalanceDetailKey] = detail
		}
		stored.SetOtherInfo(info)
		write.Summary, _ = novelAIAccountSummary(stored, account, now)
		if !changed && (!known || float64(sum) == balance) {
			return nil, nil
		}
		return columns, nil
	})
	write.Written = written
	if !written {
		write.CrossedUsedUp, write.CrossedInactive = nil, nil
	}
	return write, err
}

// saturatingAdd adds two Anlas counts without wrapping.
func saturatingAdd(sum, value int64) int64 {
	if value > 0 && sum > math.MaxInt64-value {
		return math.MaxInt64
	}
	return sum + value
}

// noteNovelAIEpisodes moves a key's alert episodes to its new reading and
// tells whether it is due a notice: on entering used_up, which only
// available (or a subscription below Opus) ends, and on a subscription that
// stops being active, which any active state ends; at most one of each kind
// every novelAINoticeGap, and only when notify.
func noteNovelAIEpisodes(reading *NovelAIKeyReading, notify bool, now time.Time) (usedUp, inactive bool) {
	gap := int64(novelAINoticeGap / time.Second)
	switch state := NovelAIV5State(reading); state {
	case NovelAIV5UsedUp:
		if reading.UsedUpSince == 0 {
			reading.UsedUpSince = now.Unix()
			if notify && now.Unix()-reading.UsedUpNotifiedAt >= gap {
				reading.UsedUpNotifiedAt, usedUp = now.Unix(), true
			}
		}
	case NovelAIV5Available, NovelAIV5None:
		reading.UsedUpSince = 0
	}
	if NovelAIV5State(reading) != NovelAIV5Inactive {
		reading.InactiveSince = 0
		return usedUp, false
	}
	if reading.InactiveSince == 0 {
		reading.InactiveSince = now.Unix()
		if notify && now.Unix()-reading.InactiveNotifiedAt >= gap {
			reading.InactiveNotifiedAt, inactive = now.Unix(), true
		}
	}
	return usedUp, inactive
}

// RemapNovelAIAccountKeys moves the readings of a NovelAI channel whose keys
// change from keyBefore to stored.Key with the keys they were taken with:
// each reading goes to the index of the same key (duplicates in order), and
// the reading of a removed key is dropped. It runs in UpdateChannelLocked,
// so the readings change in the same write as the keys; KeysChangedAt makes
// a reading taken against the old keys fail its write and be checked again.
// The balance follows on the next UpdateChannelNovelAIAccount.
func RemapNovelAIAccountKeys(stored *Channel, keyBefore string) {
	if stored.Type != constant.ChannelTypeNovelAI {
		return
	}
	account := stored.GetNovelAIAccount()
	before := novelAIKeys(&Channel{Key: keyBefore, ChannelInfo: stored.ChannelInfo})
	after := novelAIKeys(stored)
	taken := make([]bool, len(after))
	moved := make(map[string]NovelAIKeyReading, len(account.Keys))
	for i, key := range before {
		for j := range after {
			if taken[j] || after[j] != key {
				continue
			}
			taken[j] = true
			if reading, ok := account.Keys[strconv.Itoa(i)]; ok {
				moved[strconv.Itoa(j)] = reading
			}
			break
		}
	}
	account.Keys, account.KeysChangedAt = moved, time.Now().UnixMilli()
	info := stored.GetOtherInfo()
	info[channelNovelAIAccountKey] = account
	stored.SetOtherInfo(info)
}

// KeepNovelAIAccount is the other_info a channel edit submitted with the
// readings stored (or none when none are): only the server writes them.
func KeepNovelAIAccount(submitted, stored string) string {
	info := map[string]any{}
	if common.UnmarshalJsonStr(submitted, &info) != nil {
		return submitted
	}
	if info == nil {
		// JSON null clears the map: an empty other_info.
		info = map[string]any{}
	}
	storedInfo := map[string]any{}
	if stored != "" {
		_ = common.UnmarshalJsonStr(stored, &storedInfo)
	}
	if account, ok := storedInfo[channelNovelAIAccountKey]; ok {
		info[channelNovelAIAccountKey] = account
	} else {
		delete(info, channelNovelAIAccountKey)
	}
	encoded, err := common.Marshal(info)
	if err != nil {
		return submitted
	}
	return string(encoded)
}

// NovelAIKeyView is a key's reading as the console shows it.
type NovelAIKeyView struct {
	// Index is 0-based; the console shows Index+1.
	Index          int                  `json:"index"`
	Enabled        bool                 `json:"enabled"`
	State          string               `json:"state"`
	Estimated      bool                 `json:"estimated,omitempty"`
	Stale          bool                 `json:"stale,omitempty"`
	Contradiction  bool                 `json:"contradiction,omitempty"`
	ReadAt         int64                `json:"read_at,omitempty"`
	Source         string               `json:"source,omitempty"`
	Tier           *int64               `json:"tier,omitempty"`
	Active         *bool                `json:"active,omitempty"`
	GracePeriod    bool                 `json:"grace_period,omitempty"`
	ExpiresAt      int64                `json:"expires_at,omitempty"`
	Anlas          *int64               `json:"anlas,omitempty"`
	AnlasFixed     *int64               `json:"anlas_fixed,omitempty"`
	AnlasPurchased *int64               `json:"anlas_purchased,omitempty"`
	AnlasLow       bool                 `json:"anlas_low,omitempty"`
	Usage          *NovelAIUsageReading `json:"usage,omitempty"`
	RecoverAt      int64                `json:"recover_at,omitempty"`
	Error          string               `json:"error,omitempty"`
	ErrorAt        int64                `json:"error_at,omitempty"`
	ErrorKey       string               `json:"error_key,omitempty"`
	ErrorParams    map[string]any       `json:"error_params,omitempty"`
}

// NovelAIAccountSummary sums up a NovelAI channel's keys for its list row;
// the counts are of enabled keys.
type NovelAIAccountSummary struct {
	// State is the most urgent effective state of the enabled keys (of all
	// keys when none is enabled).
	State         string `json:"state"`
	KeysTotal     int    `json:"keys_total"`
	KeysEnabled   int    `json:"keys_enabled"`
	KeysAvailable int    `json:"keys_available"`
	KeysUsedUp    int    `json:"keys_used_up"`
	KeysLow       int    `json:"keys_low"`
	KeysInactive  int    `json:"keys_inactive"`
	KeysUnknown   int    `json:"keys_unknown"`
	// KeysReadFailed is the keys whose last read failed: those never read
	// (read_failed) and those that keep an older reading.
	KeysReadFailed     int    `json:"keys_read_failed"`
	KeysUnread         int    `json:"keys_unread"`
	KeysNone           int    `json:"keys_none"` // below Opus: no V5 allowance
	KeysAnlasLow       int    `json:"keys_anlas_low"`
	KeysStaleAttention int    `json:"keys_stale_attention"`
	Anlas              *int64 `json:"anlas,omitempty"`
	// AnlasKeys is how many enabled keys Anlas sums.
	AnlasKeys int `json:"anlas_keys"`
	// RecoverAt is the soonest expected refill of the used-up keys.
	RecoverAt    int64 `json:"recover_at,omitempty"`
	OldestReadAt int64 `json:"oldest_read_at,omitempty"`
	LatestReadAt int64 `json:"latest_read_at,omitempty"`
	// StaleReadAt is the oldest reading of the keys KeysStaleAttention
	// counts.
	StaleReadAt int64 `json:"stale_read_at,omitempty"`
	// Key is the one key of a single-key channel.
	Key *NovelAIKeyView `json:"key,omitempty"`
	// LeastLeft is the least V5 allowance left (percent plus purchased
	// percent) of the enabled keys whose usage is known, for sorting.
	LeastLeft *float64 `json:"-"`
}

// NovelAIThresholds are the limits the console names.
type NovelAIThresholds struct {
	FreeMarginPercent float64 `json:"free_margin_percent"`
	LowPercent        float64 `json:"low_percent"`
	StaleHours        int     `json:"stale_hours"`
	AnlasLowBelow     int64   `json:"anlas_low_below"`
}

// NovelAIAccountDetail is every key of a NovelAI channel.
type NovelAIAccountDetail struct {
	NovelAIAccountSummary
	// Keys lists every key by index; one without a reading is unread.
	Keys       []NovelAIKeyView  `json:"keys"`
	Thresholds NovelAIThresholds `json:"thresholds"`
}

// CurrentNovelAIThresholds returns the limits in force.
func CurrentNovelAIThresholds() NovelAIThresholds {
	return NovelAIThresholds{
		FreeMarginPercent: NovelAIV5FreeMarginPercent,
		LowPercent:        NovelAIV5LowPercent,
		StaleHours:        int(NovelAIReadingStaleAfter / time.Hour),
		AnlasLowBelow:     NovelAIAnlasLowBelow,
	}
}

// novelAIKeyView shows a key's reading.
func novelAIKeyView(index int, enabled bool, r *NovelAIKeyReading, now time.Time) NovelAIKeyView {
	state, estimated := novelAIEffectiveState(r, now)
	view := NovelAIKeyView{Index: index, Enabled: enabled, State: state, Estimated: estimated}
	if r == nil {
		return view
	}
	view.Error, view.ErrorAt, view.ErrorKey, view.ErrorParams = r.Error, r.ErrorAt, r.ErrorKey, r.ErrorParams
	if public := common.PublicErrorText(r.Error); public != r.Error {
		// An older version stored the address of a failed connection.
		view.Error, view.ErrorKey, view.ErrorParams = public, public, nil
	}
	if r.ReadAt == 0 {
		return view
	}
	tier, active := r.Tier, r.Active
	view.ReadAt, view.Source, view.Tier, view.Active = r.ReadAt, r.Source, &tier, &active
	view.GracePeriod, view.ExpiresAt = r.GracePeriod, r.ExpiresAt
	view.Anlas, view.AnlasFixed, view.AnlasPurchased = r.Anlas, r.AnlasFixed, r.AnlasPurchased
	view.AnlasLow = r.Anlas != nil && *r.Anlas < NovelAIAnlasLowBelow
	view.Usage, view.RecoverAt = r.Usage, r.RecoverAt
	view.Stale = novelAIAttention(state) && now.Unix()-r.ReadAt > int64(NovelAIReadingStaleAfter/time.Second)
	view.Contradiction = r.RefusedAt > 0 || r.Usage != nil && r.Usage.Negative && r.Usage.Percent > 0
	return view
}

// novelAIAccountSummary sums up the channel's keys by its channel_info and
// returns every key's view.
func novelAIAccountSummary(channel *Channel, account ChannelNovelAIAccount, now time.Time) (NovelAIAccountSummary, []NovelAIKeyView) {
	total := novelAIKeyCount(channel)
	views := make([]NovelAIKeyView, total)
	summary := NovelAIAccountSummary{KeysTotal: total}
	worstEnabled, worstAny := -1, -1
	var anlas int64
	for i := range total {
		var reading *NovelAIKeyReading
		if stored, ok := account.Keys[strconv.Itoa(i)]; ok {
			reading = &stored
		}
		view := novelAIKeyView(i, novelAIKeyEnabled(channel, i), reading, now)
		views[i] = view
		rank := NovelAIV5StateRank(view.State)
		if rank > worstAny {
			worstAny = rank
			if worstEnabled < 0 {
				summary.State = view.State
			}
		}
		if !view.Enabled {
			continue
		}
		summary.KeysEnabled++
		if rank > worstEnabled {
			worstEnabled, summary.State = rank, view.State
		}
		switch view.State {
		case NovelAIV5Available:
			summary.KeysAvailable++
		case NovelAIV5None:
			summary.KeysNone++
		case NovelAIV5UsedUp:
			summary.KeysUsedUp++
			if view.RecoverAt > 0 && (summary.RecoverAt == 0 || view.RecoverAt < summary.RecoverAt) {
				summary.RecoverAt = view.RecoverAt
			}
		case NovelAIV5Low:
			summary.KeysLow++
		case NovelAIV5Inactive:
			summary.KeysInactive++
		case NovelAIV5Unknown:
			summary.KeysUnknown++
		case NovelAIV5Unread:
			summary.KeysUnread++
		}
		if view.AnlasLow {
			summary.KeysAnlasLow++
		}
		if view.Error != "" {
			summary.KeysReadFailed++
		}
		// Stale for the banner and the list: a used-up, low or inactive key
		// that may have changed since; an unknown key stays unknown.
		if view.Stale && view.State != NovelAIV5Unknown {
			summary.KeysStaleAttention++
			if summary.StaleReadAt == 0 || view.ReadAt < summary.StaleReadAt {
				summary.StaleReadAt = view.ReadAt
			}
		}
		if view.Anlas != nil {
			anlas = saturatingAdd(anlas, *view.Anlas)
			summary.AnlasKeys++
		}
		if view.ReadAt > 0 {
			if summary.OldestReadAt == 0 || view.ReadAt < summary.OldestReadAt {
				summary.OldestReadAt = view.ReadAt
			}
			summary.LatestReadAt = max(summary.LatestReadAt, view.ReadAt)
		}
		if view.Usage != nil {
			left := view.Usage.Percent + view.Usage.PurchasedPercent
			if summary.LeastLeft == nil || left < *summary.LeastLeft {
				summary.LeastLeft = &left
			}
		}
	}
	if summary.State == "" {
		summary.State = NovelAIV5Unread
	}
	if summary.AnlasKeys > 0 {
		summary.Anlas = &anlas
	}
	if !channel.ChannelInfo.IsMultiKey && total == 1 {
		summary.Key = &views[0]
	}
	return summary, views
}

// NovelAIAccountDetailOf shows every key of a NovelAI channel; another
// channel type has none.
func NovelAIAccountDetailOf(channel *Channel, now time.Time) NovelAIAccountDetail {
	detail := NovelAIAccountDetail{Keys: []NovelAIKeyView{}, Thresholds: CurrentNovelAIThresholds()}
	if channel.Type != constant.ChannelTypeNovelAI {
		detail.State = NovelAIV5Unread
		return detail
	}
	detail.NovelAIAccountSummary, detail.Keys = novelAIAccountSummary(channel, channel.GetNovelAIAccount(), now)
	return detail
}

// ShowNovelAIAccount prepares a channel for a channel response: a NovelAI
// channel carries the summary of its keys (NovelAIAccount), and other_info
// no longer carries the stored readings.
func (channel *Channel) ShowNovelAIAccount(now time.Time) {
	channel.NovelAIAccount = nil
	if channel.Type == constant.ChannelTypeNovelAI {
		summary, _ := novelAIAccountSummary(channel, channel.GetNovelAIAccount(), now)
		channel.NovelAIAccount = &summary
	}
	if !strings.Contains(channel.OtherInfo, `"`+channelNovelAIAccountKey+`"`) {
		return
	}
	info := channel.GetOtherInfo()
	if _, ok := info[channelNovelAIAccountKey]; !ok {
		return
	}
	delete(info, channelNovelAIAccountKey)
	channel.SetOtherInfo(info)
}
