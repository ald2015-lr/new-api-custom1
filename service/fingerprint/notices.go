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
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
)

// Notice kinds of NotifyRoot. Each kind is its own notice type
// ("fingerprint_" + kind), so NotifyUser's per-type rate limit never makes
// one kind drop another.
const (
	// Transparency log and anchors.
	NoticeLogSelfCheckFailed = "log_self_check_failed"
	NoticeLogKeyProblem      = "log_key_problem"
	NoticeAnchorOverdue      = "anchor_overdue"
	NoticeOTSCalendarsShort  = "ots_calendars_short"
	NoticeOTSUnconfirmed     = "ots_unconfirmed"
	NoticeRekorFailed        = "rekor_failed"
	NoticeAnchorKeyMissing   = "anchor_key_missing"
	// Audit accounts and the end-to-end origin.
	NoticeAuditAccountUnfunded      = "audit_account_unfunded"
	NoticeAuditAccountLowBalance    = "audit_account_low_balance"
	NoticeAuditAccountUnauthorized  = "audit_account_unauthorized"
	NoticeAuditAccountTampered      = "audit_account_tampered"
	NoticeE2ENetworkRefused         = "e2e_network_refused"
	NoticeE2EOriginRedirect         = "e2e_origin_redirect"
	NoticeAuditAccountKeyUnreadable = "audit_account_key_unreadable"
	NoticeModelUnavailable          = "model_unavailable"
	// Passive observation.
	NoticePassiveAlarm = "passive_alarm"
	// Audit runner.
	NoticeBaselineStale          = "baseline_stale"
	NoticeBaselineAging          = "baseline_aging"
	NoticeDriftFailed            = "drift_failed"
	NoticeBaselineNotAccepted    = "baseline_not_accepted"
	NoticeBankLow                = "bank_low"
	NoticeConfirmUnresolved      = "confirm_unresolved"
	NoticeIncidentOpened         = "incident_opened"
	NoticeL1Flag                 = "l1_flag"
	NoticeL0Flag                 = "l0_flag"
	NoticeChannelReject          = "channel_reject"
	NoticeBudgetFrequencyLowered = "budget_frequency_lowered"
	NoticeBudgetConfirmOverdraft = "budget_confirm_overdraft"
	NoticeReferenceUnpriced      = "reference_unpriced"
	NoticeAuditWindowMissed      = "audit_window_missed"
	NoticeMethodIncompatible     = "method_incompatible"
	NoticeLineupReviewPending    = "lineup_review_pending"
	NoticeFillersUnavailable     = "fillers_unavailable"
	NoticeFillerCorpusLow        = "filler_corpus_low"
	NoticeFillerReviewPending    = "filler_review_pending"
	NoticeAuditStopped           = "audit_stopped"
	NoticeAccountMissing         = "account_missing"
	NoticeReferenceGroupLeak     = "reference_group_leak"
	// Quick checks (the default audit).
	NoticeQuickFinding      = "quick_finding"
	NoticeQuickConfirmed    = "quick_confirmed"
	NoticeQuickDailyStarted = "quick_daily_started"
)

const (
	// noticeMinInterval is the least time, in seconds, between two notices
	// of one kind about one subject; baseline_stale reminders wait a week.
	noticeMinInterval              int64 = 24 * 3600
	baselineStaleNoticeMinInterval int64 = 7 * 24 * 3600
	// noticeParamMaxBytes bounds a text param. Model keys, host names, group
	// names and codes fit; an answer or an upstream body does not.
	noticeParamMaxBytes = 255
)

// noticeKind is one kind of the notice table: its i18n keys and the forms
// of its dedupe subject, each with the params its text carries.
type noticeKind struct {
	subjectKey, contentKey string
	forms                  []noticeForm
}

// noticeForm is one form of a dedupe subject and the exact set of params a
// notice about such a subject carries.
type noticeForm struct {
	subject *regexp.Regexp
	params  []string
}

// noticeKinds is the notice table. The subject forms are the dedupe keys:
// a notice of a kind about a subject is sent at most once per interval, so
// a subject names exactly what one notice is about (channel_reject is per
// channel and model, so one model's REJECT does not mute another's). Params
// carry ids, counts, codes, model keys, hosts and group names only; group
// names and channel ids appear only where listed here.
var noticeKinds = map[string]noticeKind{
	NoticeLogSelfCheckFailed: {i18n.MsgFingerprintLogSelfCheckFailedSubject, i18n.MsgFingerprintLogSelfCheckFailedContent,
		noticeForms("log", "Size")},
	// Problem: missing, mismatch or no_signer.
	NoticeLogKeyProblem: {i18n.MsgFingerprintLogKeyProblemSubject, i18n.MsgFingerprintLogKeyProblemContent,
		noticeForms("log", "Problem")},
	NoticeAnchorOverdue: {i18n.MsgFingerprintAnchorOverdueSubject, i18n.MsgFingerprintAnchorOverdueContent,
		noticeForms("log", "Hours")},
	NoticeOTSCalendarsShort: {i18n.MsgFingerprintOTSCalendarsShortSubject, i18n.MsgFingerprintOTSCalendarsShortContent,
		noticeForms("checkpoint:<size>", "Size", "Accepted")},
	NoticeOTSUnconfirmed: {i18n.MsgFingerprintOTSUnconfirmedSubject, i18n.MsgFingerprintOTSUnconfirmedContent,
		noticeForms("anchor:<id>", "Id", "Size")},
	NoticeRekorFailed: {i18n.MsgFingerprintRekorFailedSubject, i18n.MsgFingerprintRekorFailedContent,
		noticeForms("anchor:<id>", "Id", "Size", "Class")},
	NoticeAnchorKeyMissing: {i18n.MsgFingerprintAnchorKeyMissingSubject, i18n.MsgFingerprintAnchorKeyMissingContent,
		noticeForms("log")},
	NoticeAuditAccountUnfunded: {i18n.MsgFingerprintAuditAccountUnfundedSubject, i18n.MsgFingerprintAuditAccountUnfundedContent,
		noticeForms("account:<id>", "Id")},
	NoticeAuditAccountLowBalance: {i18n.MsgFingerprintAuditAccountLowBalanceSubject, i18n.MsgFingerprintAuditAccountLowBalanceContent,
		noticeForms("account:<id>", "Id", "Quota")},
	NoticeAuditAccountUnauthorized: {i18n.MsgFingerprintAuditAccountUnauthorizedSubject, i18n.MsgFingerprintAuditAccountUnauthorizedContent,
		noticeForms("account:<id>", "Id")},
	// Field: the code of the user or token field that differs.
	NoticeAuditAccountTampered: {i18n.MsgFingerprintAuditAccountTamperedSubject, i18n.MsgFingerprintAuditAccountTamperedContent,
		noticeForms("account:<id>", "Id", "Field")},
	NoticeE2ENetworkRefused: {i18n.MsgFingerprintE2ENetworkRefusedSubject, i18n.MsgFingerprintE2ENetworkRefusedContent,
		noticeForms("origin:<host>", "Host")},
	NoticeE2EOriginRedirect: {i18n.MsgFingerprintE2EOriginRedirectSubject, i18n.MsgFingerprintE2EOriginRedirectContent,
		noticeForms("origin:<host>", "Host")},
	NoticeAuditAccountKeyUnreadable: {i18n.MsgFingerprintAuditAccountKeyUnreadableSubject, i18n.MsgFingerprintAuditAccountKeyUnreadableContent,
		noticeForms("account:<id>", "Id")},
	NoticeModelUnavailable: {i18n.MsgFingerprintModelUnavailableSubject, i18n.MsgFingerprintModelUnavailableContent,
		noticeForms("model:<key>", "Model", "Group")},
	// No channel id: the alarm list shows it to root.
	NoticePassiveAlarm: {i18n.MsgFingerprintPassiveAlarmSubject, i18n.MsgFingerprintPassiveAlarmContent,
		noticeForms("<model_key>/<detector>", "Model", "Detector", "Action")},
	// Reminded weekly while the baseline stays stale.
	NoticeBaselineStale: {i18n.MsgFingerprintBaselineStaleSubject, i18n.MsgFingerprintBaselineStaleContent,
		noticeForms("baseline:<id>", "Id", "Model", "Source", "Reason")},
	NoticeBaselineAging: {i18n.MsgFingerprintBaselineAgingSubject, i18n.MsgFingerprintBaselineAgingContent,
		noticeForms("baseline:<id>", "Id", "Model", "Days")},
	NoticeDriftFailed: {i18n.MsgFingerprintDriftFailedSubject, i18n.MsgFingerprintDriftFailedContent,
		noticeForms("baseline:<id>", "Id", "Model", "Run", "Class")},
	// The calibration acceptance gate of activation refused the baseline
	// calibrated from baseline Id's answers; Failed: the failed criteria.
	NoticeBaselineNotAccepted: {i18n.MsgFingerprintBaselineNotAcceptedSubject, i18n.MsgFingerprintBaselineNotAcceptedContent,
		noticeForms("baseline:<id>", "Id", "Model", "Source", "Failed")},
	// Eligible: batches left for the layer; Days: projected days until none.
	NoticeBankLow: {i18n.MsgFingerprintBankLowSubject, i18n.MsgFingerprintBankLowContent,
		noticeForms("bank:<layer>:<model_key>", "Model", "Layer", "Eligible", "Days")},
	NoticeConfirmUnresolved: {i18n.MsgFingerprintConfirmUnresolvedSubject, i18n.MsgFingerprintConfirmUnresolvedContent,
		noticeForms("model:<key>", "Model", "Run", "Attempts")},
	NoticeIncidentOpened: {i18n.MsgFingerprintIncidentOpenedSubject, i18n.MsgFingerprintIncidentOpenedContent,
		noticeForms("incident:<id>", "Id", "Model", "Path")},
	NoticeL1Flag: {i18n.MsgFingerprintL1FlagSubject, i18n.MsgFingerprintL1FlagContent,
		noticeForms("model:<key>", "Model", "Run", "Outcome")},
	NoticeL0Flag: {i18n.MsgFingerprintL0FlagSubject, i18n.MsgFingerprintL0FlagContent,
		noticeForms("model:<key>", "Model", "Run", "Outcome")},
	// Channel: the channel id.
	NoticeChannelReject: {i18n.MsgFingerprintChannelRejectSubject, i18n.MsgFingerprintChannelRejectContent,
		noticeForms("channel:<id>:<model_key>", "Model", "Channel", "Run")},
	// Day: the budget day as the runner names it in the subject.
	NoticeBudgetFrequencyLowered: {i18n.MsgFingerprintBudgetFrequencyLoweredSubject, i18n.MsgFingerprintBudgetFrequencyLoweredContent,
		noticeForms("budget:<pool>:<day>", "Pool", "Day", "Skipped")},
	// Over: how far the pool went over its cap, "US$0.42" or "123456
	// tokens" (budgetOverText).
	NoticeBudgetConfirmOverdraft: {i18n.MsgFingerprintBudgetConfirmOverdraftSubject, i18n.MsgFingerprintBudgetConfirmOverdraftContent,
		noticeForms("budget:<pool>:<day>", "Pool", "Day", "Over")},
	// The baseline reference Reference of model Model has no list price on
	// a side (or was deleted) while the caps are in USD.
	NoticeReferenceUnpriced: {i18n.MsgFingerprintReferenceUnpricedSubject, i18n.MsgFingerprintReferenceUnpricedContent,
		noticeForms("reference:<id>", "Reference", "Model")},
	// The window of Days UTC days from Start (YYYY-MM-DD) of model Model
	// ended without a scheduled audit.
	NoticeAuditWindowMissed: {i18n.MsgFingerprintAuditWindowMissedSubject, i18n.MsgFingerprintAuditWindowMissedContent,
		noticeForms("window:<model_key>:<day>", "Model", "Start", "Days")},
	NoticeMethodIncompatible: {i18n.MsgFingerprintMethodIncompatibleSubject, i18n.MsgFingerprintMethodIncompatibleContent,
		noticeForms("model:<key>", "Model", "Version", "Baseline")},
	NoticeLineupReviewPending: {i18n.MsgFingerprintLineupReviewPendingSubject, i18n.MsgFingerprintLineupReviewPendingContent,
		noticeForms("lineup", "Count")},
	// Reason: a shortage code of the fillers (no_active_corpus,
	// pinned_corpus_unavailable, corpus_exhausted, corpus_short).
	NoticeFillersUnavailable: {i18n.MsgFingerprintFillersUnavailableSubject, i18n.MsgFingerprintFillersUnavailableContent,
		noticeForms("fillers", "Reason")},
	// Left: the items left; Days: the days they last at the audits' use.
	NoticeFillerCorpusLow: {i18n.MsgFingerprintFillerCorpusLowSubject, i18n.MsgFingerprintFillerCorpusLowContent,
		noticeForms("filler_corpus:<id_text>", "Corpus", "Left", "Days")},
	NoticeFillerReviewPending: {i18n.MsgFingerprintFillerReviewPendingSubject, i18n.MsgFingerprintFillerReviewPendingContent,
		noticeForms("fillers_review", "Count")},
	NoticeAuditStopped: {i18n.MsgFingerprintAuditStoppedSubject, i18n.MsgFingerprintAuditStoppedContent,
		noticeForms("model:<key>", "Model", "Run", "Reason")},
	NoticeAccountMissing: {i18n.MsgFingerprintAccountMissingSubject, i18n.MsgFingerprintAccountMissingContent,
		noticeForms("group:<name>", "Group", "Model")},
	// Either Reference (a reference whose channel is in another group,
	// subject reference:<id>) or Group (an audit group that can use the
	// reference group, subject group:<name>).
	NoticeReferenceGroupLeak: {i18n.MsgFingerprintReferenceGroupLeakSubject, i18n.MsgFingerprintReferenceGroupLeakContent,
		slices.Concat(noticeForms("reference:<id>", "Reference", "Run"), noticeForms("group:<name>", "Group", "Run"))},
	// A site-path quick check of site name Model found signs of Detected (a
	// detected model id or family code): pending review on the user page.
	NoticeQuickFinding: {i18n.MsgFingerprintQuickFindingSubject, i18n.MsgFingerprintQuickFindingContent,
		noticeForms("quick:<name>", "Model", "Detected")},
	// The finding repeated on another day: the user page shows a mismatch.
	NoticeQuickConfirmed: {i18n.MsgFingerprintQuickConfirmedSubject, i18n.MsgFingerprintQuickConfirmedContent,
		noticeForms("quick:<name>", "Model", "Detected")},
	// The first scheduled quick checks of an install: Names planned today,
	// USD the daily cap as text.
	NoticeQuickDailyStarted: {i18n.MsgFingerprintQuickDailyStartedSubject, i18n.MsgFingerprintQuickDailyStartedContent,
		noticeForms("quick_checks", "Names", "USD")},
}

// noticeSubjectPlaceholder matches a placeholder of a subject form.
var noticeSubjectPlaceholder = regexp.MustCompile(`<[a-z_]+>`)

// noticeForms compiles a subject form with its params: <id> and <size>
// stand for a decimal number, any other placeholder for text without
// control characters, and everything else must match literally.
func noticeForms(subject string, params ...string) []noticeForm {
	expr := noticeSubjectPlaceholder.ReplaceAllStringFunc(regexp.QuoteMeta(subject), func(placeholder string) string {
		if placeholder == "<id>" || placeholder == "<size>" {
			return `[0-9]+`
		}
		return `\P{Cc}+`
	})
	return []noticeForm{{subject: regexp.MustCompile("^" + expr + "$"), params: params}}
}

// NotifyRoot sends one root notice of kind about subject, at most once per
// interval (24 hours; 7 days for baseline_stale). The dedupe row is marked
// only after a send reached at least one root user, so a dropped notice is
// retried at the next occasion. sent reports whether it was sent now.
//
// subject must be UTF-8 and have a form the notice table gives for kind,
// and params must hold exactly that form's params, each an integer or a
// text of at most 255 bytes without control characters. A notice that
// breaks these rules is refused before anything is read or sent: notices
// carry ids, counts, codes, model keys and hosts, never a secret, an answer
// or an upstream body, and a notice missing a param would mute the complete
// one for its interval.
//
// Call it after commit, never inside a transaction: it reads and writes
// fp_admin_notices through model.DB. Without Deps.NotifyRoot nothing is
// sent or marked.
func NotifyRoot(kind, subject string, params map[string]any) (sent bool, err error) {
	notice, ok := noticeKinds[kind]
	if !ok {
		return false, fmt.Errorf("fingerprint: unknown notice kind %q", kind)
	}
	// Go's regexp reads an invalid byte as U+FFFD, which the forms accept.
	if !utf8.ValidString(subject) {
		return false, fmt.Errorf("fingerprint: notice subject of kind %s is not UTF-8", kind)
	}
	formIndex := slices.IndexFunc(notice.forms, func(form noticeForm) bool { return form.subject.MatchString(subject) })
	if formIndex < 0 {
		return false, fmt.Errorf("fingerprint: notice subject %q does not fit notice kind %s", subject, kind)
	}
	form := notice.forms[formIndex]
	for _, name := range form.params {
		if _, ok := params[name]; !ok {
			return false, fmt.Errorf("fingerprint: notice kind %s about %q needs param %s", kind, subject, name)
		}
	}
	for name, value := range params {
		if !slices.Contains(form.params, name) {
			return false, fmt.Errorf("fingerprint: notice kind %s about %q has no param %s", kind, subject, name)
		}
		switch v := value.(type) {
		case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		case string:
			if len(v) > noticeParamMaxBytes || !utf8.ValidString(v) || strings.ContainsFunc(v, unicode.IsControl) {
				return false, fmt.Errorf("fingerprint: notice param %s of kind %s is not a short single-line text", name, kind)
			}
		default:
			return false, fmt.Errorf("fingerprint: notice param %s of kind %s is a %T, not an integer or a text", name, kind, value)
		}
	}
	if params == nil {
		params = map[string]any{}
	}

	deps := CurrentDeps()
	if deps.NotifyRoot == nil {
		return false, nil
	}
	now := deps.Now().Unix()
	interval := noticeMinInterval
	if kind == NoticeBaselineStale {
		interval = baselineStaleNoticeMinInterval
	}
	due, err := model.DueFpAdminNotice(kind, subject, now, interval)
	if err != nil || !due {
		return false, err
	}
	detail, err := common.Marshal(params)
	if err != nil {
		return false, err
	}
	count := deps.NotifyRoot("fingerprint_"+kind, func(lang string) (string, string) {
		return i18n.Translate(lang, notice.subjectKey, params), i18n.Translate(lang, notice.contentKey, params)
	})
	if count <= 0 {
		return false, nil
	}
	return true, model.MarkFpAdminNotice(kind, subject, now, string(detail))
}
