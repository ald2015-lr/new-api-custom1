package novelai

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"

	"github.com/gin-gonic/gin"
)

// A request a key cannot pay for goes, unchanged, to the channel's other
// keys before anything else happens to it (sendOnChannelKeys). A key cannot
// pay when NovelAI answers 402, when a 402 marked it out of Anlas for a call
// at least as dear (baseCannotPay, which also notes a V5 image NovelAI
// charged although the account read showed its allowance), or when its
// account read shows fewer Anlas than the call costs it (keyCannotPay). Keys
// known not to pay from what is stored are skipped before the request waits
// for them, the others after their account read or NovelAI's 402. Each key
// gets the request at most once an attempt, and the request holds one key at
// a time: it releases a key before it waits for the next. NovelAI's other
// answers (429, 400, 5xx) and a send that may have reached NovelAI end the
// attempt as before.
//
// Once no key of the channel can pay, the attempt fails with the relay's
// own no-Anlas 503 when the relay will try another channel
// (relayTriesAnotherChannel): another channel may serve the request in full.
// On the relay's last attempt, with the free fallback on, a key whose
// account can make the free form serves it within Opus's free limits
// (withoutAnlas), also when the lines of the keys not tried yet are full.
// Otherwise the attempt fails with the no-Anlas 503 once a key refused the
// request in it; when every key was skipped before it was held, the request
// goes as asked to one of them and NovelAI's answer decides. A key that
// refused costs nothing: NovelAI made no image, and the attempt is billed by
// the key that served it (settleBill).
//
// Among the keys a request may take, the line it waits in is chosen by rank
// first (keyRank, from what is stored only: the standing account read and a
// 402's mark): a key on which the call is free, then one whose account is
// not known, and one on which it costs Anlas last. So a request NovelAI may
// generate free waits for a free key while that key's line has room, rather
// than spend another key's Anlas.
//
// A key taken as one that may make the call free whose account read then
// shows it costing Anlas there is put off (paidKeys) while another key not
// known to cost Anlas for it (no standing read, or one showing it free) has
// room in its line: the request releases the key and goes on to those keys,
// each read once as it is held, and is served on the first whose read shows
// the call free there. Once a key was put off, a key whose read does not show
// the call free is put off too. When no key is left that may make it free,
// the request goes as asked to the keys put off, the first one preferred,
// each at most once, and is billed by the key that served it. A key is read
// once an attempt (Adaptor.useKey). A body that cannot be sent again is not
// put off: a 402 on the next key would leave it nowhere to go.

const (
	// keyRankFree: the key's account read shows the call's first image free
	// on the key, or the call costs the same on every key.
	keyRankFree = 0
	// keyRankUnknown: no account read (none, or the read failed).
	keyRankUnknown = 1
	// keyRankPaid: the account read, or a 402 to a V5 image priced free,
	// shows that the call costs Anlas on the key.
	keyRankPaid = 2
)

// keyRank is key's rank for call by account (the key's account read, nil
// when there is none or it failed) and a 402's mark on the key; it never
// reads. A call outside the free limits costs Anlas on every key: no
// preference.
func keyRank(call *callShape, account *Subscription, key string) int {
	if call == nil || !call.freeShape() {
		return keyRankFree
	}
	refusal, marked := baseRefused(key)
	switch {
	case account != nil && call.freeFor(pricedAccount(call, account, refusal, marked)):
		return keyRankFree
	case account != nil, marked && refusal.v5NotFree && call.v5():
		return keyRankPaid
	}
	return keyRankUnknown
}

// ranked is choice with each key ranked for call by its standing read
// (keyRank) on NovelAI's own host, where the request's line is chosen;
// elsewhere it is choice as it is.
func ranked(choice keyChoice, call *callShape, official bool) keyChoice {
	if !official {
		return choice
	}
	choice.ranks = make([]int, len(choice.keys))
	for i, key := range choice.keys {
		choice.ranks[i] = keyRank(call, storedAccount(key.key), key.key)
	}
	return choice
}

// keyTry is what one key of the channel did with the request in one
// attempt: skipped (outcome says why), refused it with NovelAI's 402
// (refused), put off for costing Anlas (costsAnlas), or answered it. why is
// the reason the key cannot pay, for the error of a request no key serves.
type keyTry struct {
	key        generationKey
	outcome    string
	refused    *keptAnswer
	why        string
	costsAnlas bool
}

// sendOnChannelKeys sends the base generation to the first of the channel's
// keys that can pay for it and returns its answer with the release of the
// key that gave it. NovelAI's 402 never comes back as the answer: it ends in
// the no-Anlas error, or on the relay's last attempt in the free fallback
// where the channel has it on. On an error every key it held is released.
func (a *Adaptor) sendOnChannelKeys(c *gin.Context, info *relaycommon.RelayInfo, requestBody io.Reader) (*http.Response, func(), error) {
	ctx := c.Request.Context()
	official := info.ChannelType == constant.ChannelTypeNovelAI && isNovelAIImageHost(info.ChannelBaseUrl)
	fallback := info.ChannelOtherSettings.NovelAIFreeFallback
	choice := channelKeyChoice(info)
	deadline := time.Now().Add(generationMaxWait)
	_, resendable := requestBody.(common.ReplayableBody)
	limit := info.ChannelOtherSettings.EffectiveNovelAIQueueLimit()
	var tries []keyTry
	// paidKeys are the keys put off for costing Anlas, in the order put off.
	var paidKeys []generationKey
	var release func()
	sends := 0
	for {
		candidates, skipped := a.keysToTry(choice, tries, official)
		for _, skip := range skipped {
			logger.LogInfo(c, common.LogText("NovelAI channel #%d key #%d skipped: %s", info.ChannelId, skip.key.index, skip.why))
		}
		tries = append(tries, skipped...)
		// The keys put off come last, the first one preferred among them.
		if len(paidKeys) > 0 && candidates.preferred < 0 {
			candidates.preferred = len(candidates.keys)
		}
		for _, key := range paidKeys {
			candidates.keys = append(candidates.keys, key)
			candidates.ranks = append(candidates.ranks, keyRankPaid)
		}
		if len(candidates.keys) == 0 {
			break
		}
		if len(tries) > 0 && ctx.Err() != nil {
			a.recordKeyTries(c, info, choice, tries)
			return nil, nil, clientLeftError(ctx.Err())
		}
		var apiErr *types.NewAPIError
		if release, apiErr = holdGeneration(c, info, candidates, deadline); apiErr != nil {
			// The lines of the keys left are full. On the relay's last
			// attempt a key the request already went to may still serve it
			// within the free limits.
			if apiErr.GetErrorCode() == types.ErrorCodeNovelAIKeyBusy && fallback && official && (resendable || sends == 0) &&
				slices.ContainsFunc(tries, func(try keyTry) bool { return a.makesFreeForm(try.key) }) && !relayTriesAnotherChannel(c, info) {
				break
			}
			a.recordKeyTries(c, info, choice, tries)
			return nil, nil, apiErr
		}
		held := generationKey{index: info.ChannelMultiKeyIndex, key: info.ApiKey}
		// A key put off gets the request once.
		paidKeys = slices.DeleteFunc(paidKeys, func(key generationKey) bool { return key == held })
		try := keyTry{key: held}
		a.useKey(c, info)
		if ctx.Err() != nil {
			// The client left during the account read: nothing was sent.
			release()
			a.recordKeyTries(c, info, choice, tries)
			return nil, nil, clientLeftError(ctx.Err())
		}
		if official {
			try.why = keyCannotPay(a.call, a.account, info.ApiKey)
		}
		if try.why == "" && official && resendable && candidates.ranks[slices.Index(candidates.keys, held)] != keyRankPaid {
			// Taken as a key that may make the call free.
			rank := keyRank(a.call, a.account, info.ApiKey)
			putOff := len(paidKeys) > 0 && rank != keyRankFree
			if len(paidKeys) == 0 && a.account != nil && rank == keyRankPaid {
				var mayBeFree []generationKey
				for _, key := range candidates.keys {
					if key != held && keyRank(a.call, storedAccount(key.key), key.key) != keyRankPaid {
						mayBeFree = append(mayBeFree, key)
					}
				}
				putOff = lineHasRoom(mayBeFree, limit)
			}
			if putOff {
				try.costsAnlas, try.outcome = true, "the call costs Anlas on its account, so it goes after the keys that may generate it free"
				tries, paidKeys = append(tries, try), append(paidKeys, held)
				logger.LogInfo(c, common.LogText("NovelAI channel #%d key #%d: the request costs Anlas there, so the channel's keys that may generate it free are tried first", info.ChannelId, held.index))
				release()
				release = nil
				continue
			}
		}
		if try.why == "" {
			if apiErr := a.reserveWorst(c, info); apiErr != nil {
				release()
				return nil, nil, apiErr
			}
			body, err := bodyForKey(requestBody, sends)
			if err != nil {
				release()
				return nil, nil, err
			}
			sends++
			var resp *http.Response
			if resp, try.refused, try.why, err = a.sendAsAsked(c, info, body); err != nil {
				release()
				return nil, nil, err
			}
			if try.refused == nil {
				try.outcome = "served"
				if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
					try.outcome = "NovelAI answered " + strconv.Itoa(resp.StatusCode)
				}
				a.recordKeyTries(c, info, choice, append(tries, try))
				return resp, release, nil
			}
			try.outcome = try.why
		} else {
			try.outcome = "skipped after its account read: " + try.why
		}
		tries = append(tries, try)
		if len(candidates.keys) < 2 || !resendable && sends > 0 {
			break
		}
		logger.LogWarn(c, common.LogText("NovelAI channel #%d key #%d cannot pay the request (%s), trying another key of the channel", info.ChannelId, try.key.index, try.why))
		release()
		release = nil
	}
	a.recordKeyTries(c, info, choice, tries)
	// The last reason a key could not pay; a key put off for costing Anlas
	// has none.
	why := "no key of the channel can pay the request"
	for _, try := range tries {
		if try.why != "" {
			why = try.why
		}
	}
	if relayTriesAnotherChannel(c, info) {
		holdsKey := release != nil
		if holdsKey {
			release()
		}
		return nil, nil, a.noAnlasError(c, info, holdsKey, why+"; another channel may serve it")
	}

	// The relay's last attempt: the request goes to one key of the channel.
	if fallback && official && (resendable || sends == 0) && (release == nil || noFreeForm(a.call, a.account, info.ApiKey) != "") {
		held := generationKey{index: info.ChannelMultiKeyIndex, key: info.ApiKey}
		able := keyChoice{preferred: -1, mode: choice.mode}
		for _, try := range tries {
			if (release == nil || try.key != held) && a.makesFreeForm(try.key) {
				able.keys = append(able.keys, try.key)
			}
		}
		if len(able.keys) > 0 {
			if release != nil {
				release()
				release = nil
			}
			if ctx.Err() != nil {
				return nil, nil, clientLeftError(ctx.Err())
			}
			freeForm := a.call.freeForm()
			var apiErr *types.NewAPIError
			if release, apiErr = holdGeneration(c, info, ranked(able, &freeForm, official), deadline); apiErr != nil {
				return nil, nil, apiErr
			}
			a.useKey(c, info)
		}
	}
	if release == nil {
		if slices.ContainsFunc(tries, func(try keyTry) bool { return try.refused != nil }) {
			// A key refused the request in this attempt and the others are
			// known not to pay for it: it waits in no line again.
			return nil, nil, a.noAnlasError(c, info, false, why)
		}
		// No key refused the request in this attempt, each was known not
		// to pay for it before anything was sent to it: one of them gets
		// it, and NovelAI's answer decides.
		if len(tries) > 0 && ctx.Err() != nil {
			return nil, nil, clientLeftError(ctx.Err())
		}
		var apiErr *types.NewAPIError
		if release, apiErr = holdGeneration(c, info, ranked(choice, a.call, official), deadline); apiErr != nil {
			return nil, nil, apiErr
		}
		a.useKey(c, info)
	}
	end := generationKey{index: info.ChannelMultiKeyIndex, key: info.ApiKey}
	if i := slices.IndexFunc(tries, func(try keyTry) bool { return try.key == end && try.refused != nil }); i >= 0 {
		// The key refused the request as sent in this attempt.
		if !fallback {
			release()
			return nil, nil, a.noAnlasError(c, info, true, tries[i].why)
		}
		resp, err := a.withoutAnlas(c, info, requestBody, tries[i].refused, tries[i].why)
		if err != nil {
			release()
			return nil, nil, err
		}
		return resp, release, nil
	}
	if apiErr := a.reserveWorst(c, info); apiErr != nil {
		release()
		return nil, nil, apiErr
	}
	resp, err := a.sendBase(c, info, requestBody, sends)
	if err != nil {
		release()
		return nil, nil, err
	}
	return resp, release, nil
}

// keysToTry are the keys of choice the request may still go to in the
// attempt: not tried yet, and on NovelAI's own host not known to be unable
// to pay for it from what is stored (a 402's mark, the account read that
// stands), or with the free allowance only not known to be unable to make
// its free form free (freeOnlyBlocked), with preferred at the distributor's
// pick while it is among them, ranked for the call there (keyRank); and the
// keys it skips for that, with why.
func (a *Adaptor) keysToTry(choice keyChoice, tries []keyTry, official bool) (keyChoice, []keyTry) {
	candidates := keyChoice{preferred: -1, mode: choice.mode}
	var skipped []keyTry
	for i, key := range choice.keys {
		if slices.ContainsFunc(tries, func(try keyTry) bool { return try.key == key }) {
			continue
		}
		if official {
			var why string
			if a.freeOnly {
				// No key a 402 or the standing read (a failed one too) shows
				// cannot generate the free form free.
				why = noFreeForm(a.call, nil, key.key)
				if read, standing := standingRead(key.key); why == "" && standing {
					why = freeOnlyBlocked(a.call, read.subscription, read.failure, key.key)
				}
			} else {
				why = keyCannotPay(a.call, storedAccount(key.key), key.key)
			}
			if why != "" {
				skipped = append(skipped, keyTry{key: key, outcome: "skipped: " + why, why: why})
				continue
			}
		}
		if i == choice.preferred {
			candidates.preferred = len(candidates.keys)
		}
		candidates.keys = append(candidates.keys, key)
	}
	return ranked(candidates, a.call, official), skipped
}

// keyCannotPay says why key, on NovelAI's own host, is known not to pay for
// call, "" when it is not known to: the call costs the account (account,
// nil when not read) at least as much as one NovelAI refused on the key with
// 402 (its mark), or more than the Anlas its account read shows. A call
// that costs the account nothing (an Opus image within the free limits) is
// never refused this way.
func keyCannotPay(call *callShape, account *Subscription, key string) string {
	if call == nil {
		return ""
	}
	refusal, marked := baseRefused(key)
	needed := call.chargedAnlas(pricedAccount(call, account, refusal, marked))
	switch {
	case needed <= 0:
	case marked && needed >= refusal.needed:
		return fmt.Sprintf("the key was out of Anlas until %s (NovelAI refused about %d Anlas)", refusal.until.Format(time.TimeOnly), refusal.needed)
	case account != nil && account.Anlas != nil && *account.Anlas < int64(needed):
		return fmt.Sprintf("the account has %d Anlas, the request costs about %d", *account.Anlas, needed)
	}
	return ""
}

// pricedAccount is the account the key's Anlas are judged by: its read, or
// opusAccount when not read; while a 402 marked the key for a V5 image the
// relay priced free (v5NotFree), a V5 call is judged without the V5
// allowance, which NovelAI showed used up whatever the read says. It never
// prices what the user pays.
func pricedAccount(call *callShape, account *Subscription, refusal anlasRefusal, marked bool) *Subscription {
	if account == nil {
		account = opusAccount
	}
	if marked && refusal.v5NotFree && call != nil && call.v5() && account.V5Available() {
		return account.withV5UsedUp()
	}
	return account
}

// makesFreeForm tells that key's account, as its read stands, may make the
// call's free form (noFreeForm): a key the free fallback may serve the
// request on.
func (a *Adaptor) makesFreeForm(key generationKey) bool {
	return noFreeForm(a.call, storedAccount(key.key), key.key) == ""
}

// relayTriesAnotherChannel tells that the relay will try another channel
// after this attempt fails with the no-Anlas 503: the retry loop's decision
// (service.DecideRelayRetry) for that error with the attempts it has left
// after this one (info.RetryAttemptsLeft, which follows auto cross-group
// retry to its last group). The free fallback waits for the attempt after
// which it will not, so that a channel that can serve the request in full
// gets it first.
func relayTriesAnotherChannel(c *gin.Context, info *relaycommon.RelayInfo) bool {
	probe := types.NewErrorWithStatusCode(errors.New("no key of the channel can pay the request"), types.ErrorCodeServiceQuotaExhausted, http.StatusServiceUnavailable)
	return service.DecideRelayRetry(c, probe, info.RetryAttemptsLeft).Action == "retry"
}

// relayAttempt is the attempt's 1-based place in the request's retry chain
// (the channels it used, admin_info.use_channel), which, unlike RetryIndex,
// never repeats when cross-group retry moves on to the next auto group.
func relayAttempt(c *gin.Context) int {
	return max(len(c.GetStringSlice("use_channel")), 1)
}

// resentBody is a fresh reader of a replayable body for another key, itself
// replayable, so that its request gets the body's length and GetBody
// (channel.ApplyUpstreamBodyMetadata).
type resentBody struct {
	io.ReadCloser
	source common.ReplayableBody
}

func (b *resentBody) Size() int64 { return b.source.Size() }

func (b *resentBody) NewReader() (io.ReadCloser, error) { return b.source.NewReader() }

// bodyForKey is the body of the base generation's send number sends (0 for
// the first): requestBody itself first, then the same bytes again from a
// fresh reader. A body that is not replayable is sent once.
func bodyForKey(requestBody io.Reader, sends int) (io.Reader, error) {
	if sends == 0 {
		return requestBody, nil
	}
	replayable, ok := requestBody.(common.ReplayableBody)
	if !ok {
		return nil, errors.New("the request body cannot be sent again")
	}
	reader, err := replayable.NewReader()
	if err != nil {
		return nil, err
	}
	return &resentBody{ReadCloser: reader, source: replayable}, nil
}

// recordKeyTries records, for the admins, what each key of a multi-key
// channel did with the request in the attempt (by index only), once one was
// skipped, refused it or was put off for costing Anlas: diagnostic
// novelai_key_failover of the attempt.
func (a *Adaptor) recordKeyTries(c *gin.Context, info *relaycommon.RelayInfo, choice keyChoice, tries []keyTry) {
	if len(choice.keys) < 2 || !slices.ContainsFunc(tries, func(try keyTry) bool { return try.why != "" || try.costsAnlas }) {
		return
	}
	outcomes := make([]string, 0, len(tries))
	for _, try := range tries {
		outcomes = append(outcomes, fmt.Sprintf("key #%d: %s", try.key.index, try.outcome))
	}
	info.RecordConversionDiagnostics(c, []types.ConversionDiagnostic{{
		Code: "novelai_key_failover", Path: "attempt " + strconv.Itoa(relayAttempt(c)), Severity: types.ConversionDiagnosticWarning,
		From: info.RelayFormat, To: relayconstant.RelayFormatNovelAI, Message: strings.Join(outcomes, "; "),
	}})
}
