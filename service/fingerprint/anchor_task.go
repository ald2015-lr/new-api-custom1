/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
package fingerprint

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"gorm.io/gorm"
)

// The anchor task (spec §11.1) runs hourly and decides itself when a new
// anchor set is due, so a failed run is retried within the hour: an anchor
// set is one checkpoint's Rekor entry and OpenTimestamps submissions, begun
// at most once per 23 hours.
const (
	// anchorCallTimeout bounds every outbound request: the strict client
	// has no timeout of its own.
	anchorCallTimeout = 30 * time.Second
	// A new set is begun 23 hours after the last one; missing parts of a set
	// (a calendar that refused, a Rekor entry not yet prepared) are tried
	// again for 24 hours after it began.
	anchorSetInterval = 23 * 3600
	anchorSetWindow   = 24 * 3600
	// anchorOverdueAfter is how long the log may go without a confirmed
	// Rekor anchor before root is told.
	anchorOverdueAfter = 36 * 3600
	// otsUpgradesPerRun bounds the OpenTimestamps upgrades of one run.
	otsUpgradesPerRun = 50
	// anchorRecentSets is how many of the newest anchor sets a run looks at;
	// an older set is looked at again while its anchor entry may be due: its
	// Rekor anchor was confirmed in the run, or less than 48 hours before.
	anchorRecentSets = 3
	anchorLateWindow = 2 * anchorSetWindow
	// otsMinCalendars is how many calendars must accept a checkpoint.
	otsMinCalendars = 3
)

// anchorReply is a reply to an outbound anchor request.
type anchorReply struct {
	Status int
	Header http.Header
	Body   []byte
}

// anchorStatusError is a reply with a status the caller did not expect.
type anchorStatusError struct {
	Status int
}

func (e *anchorStatusError) Error() string { return fmt.Sprintf("http_%d", e.Status) }

// anchorTransportError is a request that got no complete reply.
type anchorTransportError struct {
	err error
}

func (e *anchorTransportError) Error() string { return "transport: " + e.err.Error() }
func (e *anchorTransportError) Unwrap() error { return e.err }

// errAnchorReplyTooLarge is a reply longer than its cap.
var errAnchorReplyTooLarge = errors.New("reply_too_large")

// anchorFetch sends one request through CurrentDeps().HTTPClient (the
// strict protected client in production) with a 30 second deadline and
// reads at most maxBytes of the reply; a longer reply is an error. A
// redirect is never followed: anchors reach only the configured Rekor URL,
// calendars, header sources and allowlisted pending URIs, so a 3xx is
// returned to the caller as an unexpected status.
func anchorFetch(ctx context.Context, method, rawURL string, header http.Header, body []byte, maxBytes int64) (*anchorReply, error) {
	configured := CurrentDeps().HTTPClient
	if configured == nil {
		return nil, errHTTPClientMissing
	}
	client := *configured
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	ctx, cancel := context.WithTimeout(ctx, anchorCallTimeout)
	defer cancel()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, reader)
	if err != nil {
		return nil, err
	}
	for name, values := range header {
		for _, value := range values {
			req.Header.Add(name, value)
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, &anchorTransportError{err: err}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, &anchorTransportError{err: err}
	}
	if int64(len(data)) > maxBytes {
		return nil, errAnchorReplyTooLarge
	}
	return &anchorReply{Status: resp.StatusCode, Header: resp.Header, Body: data}, nil
}

// anchorFailureText is the last_error text of a failed attempt: its class
// for a status, a timeout or another transport failure, otherwise the
// package's own description.
func anchorFailureText(err error) string {
	var status *anchorStatusError
	var transport *anchorTransportError
	switch {
	case errors.As(err, &status):
		return status.Error()
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.As(err, &transport):
		return "transport"
	}
	return err.Error()
}

// sendAnchorNotice sends the root notice kind about subject and reports
// whether it was sent now; a notice that cannot be sent writes one server
// log line. Anchor rows are written outside transactions, so this is never
// called inside one.
func sendAnchorNotice(kind, subject string, params map[string]any) bool {
	sent, err := logRootNotice(kind, subject, params)
	if err != nil {
		common.SysError(common.LogText("fingerprint log notice %s could not be sent: %s", kind, err.Error()))
	}
	return sent
}

func anchorNoticeSubject(id int64) string { return "anchor:" + strconv.FormatInt(id, 10) }

func checkpointSubject(size int64) string { return "checkpoint:" + strconv.FormatInt(size, 10) }

// AnchorSummary is what one anchor task run did: Rekor anchors confirmed,
// OpenTimestamps submissions accepted, OpenTimestamps proofs confirmed and
// anchor entries appended.
type AnchorSummary struct {
	Rekor         int `json:"rekor"`
	OTSSubmitted  int `json:"ots_submitted"`
	OTSConfirmed  int `json:"ots_confirmed"`
	AnchorEntries int `json:"anchor_entries"`
}

// RunAnchorTask is one run of the anchor task fingerprint_log_anchor:
//  1. it resends the prepared Rekor anchors that are due (SubmitRekorAnchor);
//  2. it asks for the upgrades of at most 50 due OpenTimestamps proofs
//     (UpgradeOTS); a proof still unconfirmed 48 hours after its submission
//     sends ots_unconfirmed once, after 14 days it fails;
//  3. it begins an anchor set on the newest checkpoint when the checkpoint
//     is newer than the last set and that set began at least 23 hours ago,
//     and within 24 hours of a set's beginning it completes the set: a Rekor
//     anchor prepared and sent, the digest submitted to every calendar that
//     has not accepted it;
//  4. it appends the anchor entry (subject checkpoint:<size>, once) of each
//     set whose Rekor anchor is confirmed and which at least 3 calendars
//     accepted, or which began 24 hours ago: the 3 newest sets, and an older
//     set whose Rekor anchor was confirmed in this run or less than 48 hours
//     ago (by Rekor's integrated time), so a late confirmation or a failed
//     append still gets its entry;
//  5. it sends anchor_overdue after 36 hours without a confirmed Rekor
//     anchor, and ots_calendars_short for a set fewer than 3 calendars
//     accepted within 24 hours.
//
// Without a usable anchor key, or with one the log does not list, Rekor is
// skipped and anchor_key_missing is sent; OpenTimestamps runs on. Failures
// of single anchors are stored on them; the error joins what could not be
// stored or submitted.
func RunAnchorTask(ctx context.Context) (AnchorSummary, error) {
	initialized, err := LogInitialized()
	if err != nil {
		return AnchorSummary{}, err
	}
	if !initialized {
		return AnchorSummary{}, ErrLogNotInitialized
	}
	s := operation_setting.GetFingerprintSetting()
	r := &anchorRun{
		ctx:       ctx,
		now:       CurrentDeps().Now().Unix(),
		rekorURL:  s.LogRekorURL,
		calendars: s.OTSCalendars(),
		rekor:     &rekorSession{logID: s.LogRekorLogID},
	}
	if r.signer, err = LoadAnchorSigner(); err != nil {
		r.fail(err)
	}
	if r.signer == nil {
		sendAnchorNotice(NoticeAnchorKeyMissing, logNoticeSubject, nil)
	}
	r.retryRekor()
	r.upgradeOTS()
	r.anchorSets()
	r.checkOverdue()
	return r.summary, errors.Join(r.errs...)
}

// anchorRun is the state of one RunAnchorTask.
type anchorRun struct {
	ctx       context.Context
	now       int64
	signer    *AnchorSigner
	rekorURL  string
	calendars []string
	rekor     *rekorSession
	// confirmed holds the checkpoint sizes of the Rekor anchors confirmed
	// in this run.
	confirmed []int64
	summary   AnchorSummary
	errs      []error
}

func (r *anchorRun) fail(err error) {
	if err != nil {
		r.errs = append(r.errs, err)
	}
}

// stopped reports, once, that the run's context ended.
func (r *anchorRun) stopped() bool {
	err := r.ctx.Err()
	if err != nil && !slices.ContainsFunc(r.errs, func(e error) bool { return errors.Is(e, err) }) {
		r.errs = append(r.errs, err)
	}
	return err != nil
}

// submitRekor sends the prepared Rekor anchor a and counts it once
// confirmed.
func (r *anchorRun) submitRekor(a *model.FpAnchor) {
	r.fail(r.rekor.submit(r.ctx, a))
	if a.Status == model.FpAnchorStatusConfirmed {
		r.summary.Rekor++
		r.confirmed = append(r.confirmed, a.CheckpointSize)
	}
}

// retryRekor resends the prepared Rekor anchors whose next attempt is due.
func (r *anchorRun) retryRekor() {
	if r.signer == nil {
		return
	}
	due, err := model.ListDueFpAnchors(model.FpAnchorStatusPrepared, r.now, 0)
	if err != nil {
		r.fail(err)
		return
	}
	for i := range due {
		if r.stopped() {
			return
		}
		if due[i].Kind == model.FpAnchorKindRekor {
			r.submitRekor(&due[i])
		}
	}
}

// upgradeOTS asks for the upgrades of the due OpenTimestamps proofs.
func (r *anchorRun) upgradeOTS() {
	due, err := model.ListDueFpAnchors(model.FpAnchorStatusPending, r.now, otsUpgradesPerRun)
	if err != nil {
		r.fail(err)
		return
	}
	for i := range due {
		if r.stopped() {
			return
		}
		a := &due[i]
		if a.Kind != model.FpAnchorKindOTS {
			continue
		}
		_, err := UpgradeOTS(r.ctx, a)
		r.fail(err)
		if a.Status == model.FpAnchorStatusConfirmed {
			r.summary.OTSConfirmed++
			continue
		}
		r.checkUnconfirmed(a)
	}
}

// checkUnconfirmed handles a proof still pending after an upgrade: 48 hours
// after its submission root is told once (alerted_at is set only after a
// send), after 14 days the proof fails.
func (r *anchorRun) checkUnconfirmed(a *model.FpAnchor) {
	age := r.now - a.CreatedAt
	switch {
	case age >= otsGiveUpAfter:
		lastError := "not confirmed within 14 days"
		if a.LastError != "" {
			lastError += "; " + a.LastError
		}
		_, err := model.UpdateFpAnchor(a.Id, model.FpAnchorStatusPending, map[string]any{
			"status": model.FpAnchorStatusFailed, "last_error": lastError,
		})
		r.fail(err)
	case age >= otsUnconfirmedAfter && a.AlertedAt == 0:
		if sendAnchorNotice(NoticeOTSUnconfirmed, anchorNoticeSubject(a.Id), map[string]any{"Id": a.Id, "Size": a.CheckpointSize}) {
			_, err := model.UpdateFpAnchor(a.Id, model.FpAnchorStatusPending, map[string]any{"alerted_at": r.now})
			r.fail(err)
		}
	}
}

// anchorSet is the anchors of one checkpoint and when the first of them
// was made.
type anchorSet struct {
	size    int64
	started int64
	anchors []model.FpAnchor
}

// groupAnchorSets groups anchors ordered by checkpoint into sets.
func groupAnchorSets(anchors []model.FpAnchor) []anchorSet {
	var sets []anchorSet
	for _, a := range anchors {
		if n := len(sets); n > 0 && sets[n-1].size == a.CheckpointSize {
			sets[n-1].anchors = append(sets[n-1].anchors, a)
			sets[n-1].started = min(sets[n-1].started, a.CreatedAt)
			continue
		}
		sets = append(sets, anchorSet{size: a.CheckpointSize, started: a.CreatedAt, anchors: []model.FpAnchor{a}})
	}
	return sets
}

// has reports whether the set has an anchor of kind at target.
func (s *anchorSet) has(kind, target string) bool {
	return slices.ContainsFunc(s.anchors, func(a model.FpAnchor) bool { return a.Kind == kind && a.Target == target })
}

// confirmedRekor returns the set's first confirmed Rekor anchor, or nil.
func (s *anchorSet) confirmedRekor() *model.FpAnchor {
	for i := range s.anchors {
		if s.anchors[i].Kind == model.FpAnchorKindRekor && s.anchors[i].Status == model.FpAnchorStatusConfirmed {
			return &s.anchors[i]
		}
	}
	return nil
}

// acceptedOTS returns the set's OpenTimestamps anchors that are pending or
// confirmed, one per calendar, ordered by calendar.
func (s *anchorSet) acceptedOTS() []model.FpAnchor {
	var accepted []model.FpAnchor
	for _, a := range s.anchors {
		if a.Kind == model.FpAnchorKindOTS && (a.Status == model.FpAnchorStatusPending || a.Status == model.FpAnchorStatusConfirmed) &&
			!slices.ContainsFunc(accepted, func(b model.FpAnchor) bool { return b.Target == a.Target }) {
			accepted = append(accepted, a)
		}
	}
	slices.SortFunc(accepted, func(a, b model.FpAnchor) int { return strings.Compare(a.Target, b.Target) })
	return accepted
}

// anchorSets begins a due set, completes the sets younger than 24 hours,
// appends the anchor entries of complete sets and reports sets too few
// calendars accepted. Besides the newest sets it looks at the older sets
// whose Rekor anchor was confirmed late: in this run, or within 48 hours
// so that an entry whose append failed is tried again.
func (r *anchorRun) anchorSets() {
	rows, err := model.ListRecentFpAnchorSets(anchorRecentSets)
	if err != nil {
		r.fail(err)
		return
	}
	sets := groupAnchorSets(rows)
	late, err := model.ListConfirmedFpAnchorCheckpoints(model.FpAnchorKindRekor, r.now-anchorLateWindow)
	r.fail(err)
	for _, size := range slices.Concat(r.confirmed, late) {
		if slices.ContainsFunc(sets, func(s anchorSet) bool { return s.size == size }) {
			continue
		}
		rows, err := model.ListFpAnchors(0, size, 0)
		if err != nil {
			r.fail(err)
			continue
		}
		sets = append(sets, groupAnchorSets(rows)...)
	}
	slices.SortFunc(sets, func(a, b anchorSet) int { return cmp.Compare(a.size, b.size) })
	latest, err := model.GetLatestFpCheckpoint()
	if err != nil {
		r.fail(err)
		return
	}
	if latest != nil {
		n := len(sets)
		if n == 0 || latest.TreeSize > sets[n-1].size && r.now-sets[n-1].started >= anchorSetInterval {
			sets = append(sets, anchorSet{size: latest.TreeSize, started: r.now})
		}
	}
	for i := range sets {
		if r.stopped() {
			return
		}
		if r.now-sets[i].started < anchorSetWindow {
			r.completeSet(&sets[i])
		}
		r.logAnchorSet(&sets[i])
		r.checkCalendars(&sets[i])
	}
}

// completeSet makes the missing anchors of set: the Rekor anchor at the
// configured instance, prepared and sent, and a submission to every
// calendar that has not accepted the checkpoint. A calendar that refuses
// leaves no row and is asked again at the next run.
func (r *anchorRun) completeSet(set *anchorSet) {
	cp, err := model.GetFpCheckpoint(set.size)
	if err != nil {
		r.fail(err)
		return
	}
	if r.signer != nil && !set.has(model.FpAnchorKindRekor, r.rekorURL) {
		r.prepareRekor(set, cp)
	}
	digest := sha256.Sum256([]byte(cp.SignedNote))
	for _, calendar := range r.calendars {
		if set.has(model.FpAnchorKindOTS, calendar) {
			continue
		}
		if r.stopped() {
			return
		}
		receipt, err := SubmitOTS(r.ctx, calendar, digest)
		if err != nil {
			r.fail(fmt.Errorf("fingerprint: OpenTimestamps calendar %s: %s", calendar, anchorFailureText(err)))
			continue
		}
		now := CurrentDeps().Now().Unix()
		a := &model.FpAnchor{
			CheckpointSize: set.size,
			Kind:           model.FpAnchorKindOTS,
			Target:         calendar,
			Status:         model.FpAnchorStatusPending,
			Digest:         hex.EncodeToString(digest[:]),
			Receipt:        model.LongText(receipt),
			ExternalIndex:  -1,
			NextAttemptAt:  now + otsFirstUpgradeDelay,
			CreatedAt:      now,
			UpdatedAt:      now,
		}
		created, err := model.CreateFpAnchor(a)
		if err != nil {
			r.fail(err)
			continue
		}
		if created {
			r.summary.OTSSubmitted++
			set.anchors = append(set.anchors, *a)
		}
	}
}

// prepareRekor prepares and sends the Rekor anchor of set, unless the log
// does not list the anchor key at the checkpoint: such an entry would never
// verify, so root is told the key is missing.
func (r *anchorRun) prepareRekor(set *anchorSet, cp *model.FpCheckpoint) {
	_, keys, err := latestLogKeys(model.DB, cp.TreeSize)
	if err != nil {
		r.fail(err)
		return
	}
	if !slices.ContainsFunc(keys.AnchorKeys, func(k AnchorKey) bool { return k.KeyID == r.signer.KeyID }) {
		sendAnchorNotice(NoticeAnchorKeyMissing, logNoticeSubject, nil)
		return
	}
	a, err := PrepareRekorAnchor(cp, r.signer, r.rekorURL)
	if err != nil {
		r.fail(err)
		return
	}
	if a.Status == model.FpAnchorStatusPrepared {
		r.submitRekor(a)
	}
	set.anchors = append(set.anchors, *a)
}

// logAnchorSet appends the anchor entry of set once its Rekor anchor is
// confirmed and at least 3 calendars accepted it, or 24 hours after it
// began. Another master or an earlier run may have appended it already.
func (r *anchorRun) logAnchorSet(set *anchorSet) {
	rekor := set.confirmedRekor()
	if rekor == nil {
		return
	}
	accepted := set.acceptedOTS()
	if len(accepted) < otsMinCalendars && r.now-set.started < anchorSetWindow {
		return
	}
	subject := checkpointSubject(set.size)
	existing, err := model.GetLatestFpLogEntry(model.DB, model.FpLogEntryFilter{Type: string(LogEntryAnchor), Subject: subject}, 0)
	if err != nil || existing != nil {
		r.fail(err)
		return
	}
	body := AnchorBody{
		CheckpointSize:   set.size,
		CheckpointSHA256: rekor.Digest,
		Rekor:            &RekorAnchorRef{URL: rekor.Target, UUID: rekor.ExternalID, LogIndex: rekor.ExternalIndex, IntegratedTime: rekor.ConfirmedAt},
		OTS:              make([]OTSAnchorRef, 0, len(accepted)),
	}
	for _, a := range accepted {
		var receipt OTSReceipt
		if err := common.UnmarshalJsonStr(string(a.Receipt), &receipt); err != nil {
			r.fail(fmt.Errorf("fingerprint: the receipt of anchor %d: %w", a.Id, err))
			return
		}
		body.OTS = append(body.OTS, OTSAnchorRef{Calendar: a.Target, SubmittedAt: receipt.SubmittedAt})
	}
	_, appended, err := AppendForSubject(r.ctx, nil, func(*gorm.DB) (LogAppend, error) {
		return LogAppend{Type: LogEntryAnchor, Body: body, Subject: subject, UniqueSubject: true}, nil
	}, nil)
	if errors.Is(err, ErrLogSubjectExists) {
		return
	}
	r.fail(err)
	if appended {
		r.summary.AnchorEntries++
	}
}

// checkCalendars tells root, between 24 and 48 hours after set began, when
// fewer than 3 calendars accepted it.
func (r *anchorRun) checkCalendars(set *anchorSet) {
	age := r.now - set.started
	if age < anchorSetWindow || age >= 2*anchorSetWindow {
		return
	}
	if accepted := len(set.acceptedOTS()); accepted < otsMinCalendars {
		sendAnchorNotice(NoticeOTSCalendarsShort, checkpointSubject(set.size), map[string]any{"Size": set.size, "Accepted": accepted})
	}
}

// checkOverdue tells root when the newest confirmed Rekor anchor, or the
// log's creation when there is none, is more than 36 hours old.
func (r *anchorRun) checkOverdue() {
	last, err := model.GetLatestConfirmedFpAnchor(model.FpAnchorKindRekor)
	if err != nil {
		r.fail(err)
		return
	}
	var since int64
	if last != nil {
		since = last.ConfirmedAt
	} else {
		state, err := model.GetFpLogState(model.DB)
		if err != nil || state == nil {
			r.fail(err)
			return
		}
		since = state.CreatedAt
	}
	if age := r.now - since; age > anchorOverdueAfter {
		sendAnchorNotice(NoticeAnchorOverdue, logNoticeSubject, map[string]any{"Hours": age / 3600})
	}
}
