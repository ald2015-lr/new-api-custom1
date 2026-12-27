package service

import (
	"cmp"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"
)

const emptyRefundCLIUsage = `usage: new-api empty-refund import|take-back <database of the old refund site> [--apply]
       new-api empty-refund user <username> [--after-start-time] [--apply]`

// mysqlDatabaseName is what the old refund site accepts as its database name.
var mysqlDatabaseName = regexp.MustCompile(`^[A-Za-z0-9_$-]{1,64}$`)

// RunEmptyRefundCLI runs "new-api empty-refund import", which copies the
// refunds of the old refund site (model.ImportEmptyRefunds), and "new-api
// empty-refund take-back", which takes back what this site refunded for the
// same requests (model.TakeBackTwicePaidEmptyRefunds), and "new-api
// empty-refund user", which refunds all requests of one user
// (model.RefundAllOfUser). Without --apply they only count. It returns the exit
// code.
func RunEmptyRefundCLI(args []string, stdout, stderr io.Writer) int {
	if len(args) >= 2 && args[0] == "user" {
		return refundAllOfUser(args[1], args[2:], stdout, stderr)
	}
	apply := len(args) == 3 && args[2] == "--apply"
	if len(args) < 2 || (args[0] != "import" && args[0] != "take-back") || !mysqlDatabaseName.MatchString(args[1]) || (len(args) != 2 && !apply) {
		fmt.Fprintln(stderr, emptyRefundCLIUsage)
		return 2
	}
	if err := openDatabasesForCLI(); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if args[0] == "take-back" {
		return takeBackTwicePaidEmptyRefunds(args[1], apply, stdout, stderr)
	}

	var printed time.Time
	result, err := model.ImportEmptyRefunds(args[1], apply, func(step model.EmptyRefundImportStep, done, total int) {
		if done < total && time.Since(printed) < 3*time.Second {
			return
		}
		printed = time.Now()
		switch step {
		case model.EmptyRefundImportReading:
			fmt.Fprintln(stdout, common.LogText("reading the requests of the old site: %d of %d", done, total))
		case model.EmptyRefundImportCounting:
			fmt.Fprintln(stdout, common.LogText("checking the refunds of the old site: %d of %d", done, total))
		case model.EmptyRefundImportWriting:
			fmt.Fprintln(stdout, common.LogText("importing the refunds of the old site: %d of %d", done, total))
		}
	})
	fmt.Fprintln(stdout)
	if result.Foreign > 0 {
		fmt.Fprintln(stderr, common.LogText("nothing was imported: the log ids of %d requests do not fit the usage logs here, so the old site did not serve the logs of this gateway, or they were moved; instead, set the start time to the moment you stopped the old site", result.Foreign))
		return 1
	}
	fmt.Fprintln(stdout, common.LogText("new refunds: %d with %d requests, %s in total; imported before: %d, of which taken back on the old site since: %d",
		result.Refunds, result.Logs, logger.FormatQuota(int(result.Quota)), result.Existing, result.Revoked))
	if result.Completed > 0 {
		fmt.Fprintln(stdout, common.LogText("%d refunds imported before lacked requests; these are part of the numbers above", result.Completed))
	}
	if result.PaidTwice > 0 {
		fmt.Fprintln(stdout, common.LogText("%d requests were refunded on both sites and are left out", result.PaidTwice))
	}
	if result.Cleaned > 0 {
		fmt.Fprintln(stdout, common.LogText("%d requests have no usage log any more", result.Cleaned))
	}
	if result.StartTime > 0 {
		fmt.Fprintln(stdout, common.LogText("start time: %s; earlier requests are never refunded here", time.Unix(result.StartTime, 0).Format("2006-01-02 15:04:05 MST")))
	}
	if err != nil {
		fmt.Fprintln(stderr, common.LogText("stopped at an error: %s; fix the cause, then run the same command again: nothing is imported twice", err.Error()))
		return 1
	}
	if apply {
		fmt.Fprintln(stdout, common.LogText("done: the refunds of the old site are imported; no balance was changed; reload the settings page before you turn refunds on"))
	} else {
		fmt.Fprintln(stdout, common.LogText("this is a preview, nothing was changed; stop the old site, then add --apply to import"))
	}
	return 0
}

func refundAllOfUser(username string, options []string, stdout, stderr io.Writer) int {
	beforeStart, apply := true, false
	for _, option := range options {
		switch option {
		case "--after-start-time":
			beforeStart = false
		case "--apply":
			apply = true
		default:
			username = "" // a second name, or a typo in an option
		}
	}
	if username == "" || strings.HasPrefix(username, "--") {
		fmt.Fprintln(stderr, emptyRefundCLIUsage)
		return 2
	}
	if err := openDatabasesForCLI(); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	const timeLayout = "2006-01-02 15:04 MST"
	formatTime := func(unix int64) string { return time.Unix(unix, 0).Format(timeLayout) }
	formatQuota := func(quota int64) string { return logger.FormatQuota(int(quota)) }
	fmt.Fprintln(stdout, common.LogText("searching all usage logs of %s, this can take a few minutes", username))
	result, err := model.RefundAllOfUser(username, beforeStart, apply)
	fmt.Fprintln(stdout)
	if result.UserId == 0 {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintln(stdout, common.LogText("user %d (%s), refunded before: %d requests, %s", result.UserId, result.Username, result.Earlier.LogCount, formatQuota(result.Earlier.Quota)))
	if result.LogCount > 0 {
		if apply {
			fmt.Fprintln(stdout, common.LogText("refunded to the balance now: %d requests, %s, from %s to %s", result.LogCount, formatQuota(result.Quota), formatTime(result.FirstAt), formatTime(result.LastAt)))
		} else {
			fmt.Fprintln(stdout, common.LogText("can be refunded: %d requests, %s, from %s to %s", result.LogCount, formatQuota(result.Quota), formatTime(result.FirstAt), formatTime(result.LastAt)))
		}
		models := slices.SortedFunc(maps.Keys(result.Models), func(a, b string) int {
			return cmp.Or(cmp.Compare(result.Models[b].Quota, result.Models[a].Quota), strings.Compare(a, b))
		})
		for _, name := range models {
			fmt.Fprintln(stdout, common.LogText("  %s: %d requests, %s", name, result.Models[name].LogCount, formatQuota(result.Models[name].Quota)))
		}
	} else if err == nil {
		fmt.Fprintln(stdout, common.LogText("there is nothing to refund"))
	}
	if early := result.BeforeStart; early.LogCount > 0 {
		startTime := operation_setting.GetEmptyRefundSetting().StartTime
		switch {
		case startTime == 0:
			fmt.Fprintln(stdout, common.LogText("no refund start time is set: if this site had another refund system before, it may have refunded some of these already"))
		case apply:
			fmt.Fprintln(stdout, common.LogText("of these, %d requests, %s, were made before the refund start time %s", early.LogCount, formatQuota(early.Quota), formatTime(startTime)))
		default:
			fmt.Fprintln(stdout, common.LogText("of these, %d requests, %s, were made before the refund start time %s: they may have been refunded already without a record here, for example by the old refund site; --after-start-time leaves them out",
				early.LogCount, formatQuota(early.Quota), formatTime(startTime)))
		}
	}
	if result.UnknownCodes.RefundCount > 0 {
		fmt.Fprintln(stdout, common.LogText("the old refund site also gave this user %d codes, %s, and it is not known here for which requests", result.UnknownCodes.RefundCount, formatQuota(result.UnknownCodes.Quota)))
	}
	for _, skip := range []struct{ reason, text string }{
		{model.EmptyRefundSkipAborted, "not refunded, closed by the client too early: %d requests"},
		{model.EmptyRefundSkipRefused, "not refunded, refused by the model or stopped by a filter: %d requests"},
		{model.EmptyRefundSkipAnswered, "not refunded, there was an answer (a tool call, an image or text without a token count): %d requests"},
		{model.EmptyRefundSkipModel, "not refunded, no text model or an excluded model: %d requests"},
		{model.EmptyRefundSkipSubscription, "not refunded, paid by a subscription: %d requests"},
		{model.EmptyRefundSkipNotCharged, "not refunded, not charged (a free group or a channel test): %d requests"},
	} {
		if count := result.Skipped[skip.reason]; count > 0 {
			fmt.Fprintln(stdout, common.LogText(skip.text, count))
		}
	}
	if err != nil {
		fmt.Fprintln(stderr, common.LogText("stopped at an error: %s; run the same command again to go on", err.Error()))
		return 1
	}
	switch {
	case result.LogCount == 0:
	case apply:
		fmt.Fprintln(stdout, common.LogText("done: the balance was raised; none of these requests can be refunded again"))
	default:
		fmt.Fprintln(stdout, common.LogText("this is a preview, nothing was changed; add --apply to refund"))
	}
	return 0
}

func takeBackTwicePaidEmptyRefunds(database string, apply bool, stdout, stderr io.Writer) int {
	var users int
	var total model.EmptyRefundTwicePaid
	amounts := func(user model.EmptyRefundTwicePaid) string {
		text := common.LogText("%d requests, %s from the balance", user.Logs, logger.FormatQuota(int(user.Quota)))
		if user.CodeQuota > 0 {
			text += common.LogText(", %s in unused codes of the old site", logger.FormatQuota(int(user.CodeQuota)))
		}
		return text
	}
	err := model.TakeBackTwicePaidEmptyRefunds(database, apply, func(user model.EmptyRefundTwicePaid) {
		fmt.Fprintln(stdout, common.LogText("user %d (%s): %s", user.UserId, user.Username, amounts(user)))
		users++
		total.Logs += user.Logs
		total.Quota += user.Quota
		total.CodeQuota += user.CodeQuota
	})
	fmt.Fprintln(stdout)
	fmt.Fprintln(stdout, common.LogText("refunded on both sites: %d users, %s", users, amounts(total)))
	if err != nil {
		fmt.Fprintln(stderr, common.LogText("stopped at an error: %s; run the same command again to go on", err.Error()))
		return 1
	}
	if apply {
		fmt.Fprintln(stdout, common.LogText("done: the balances were reduced and the unused codes disabled; these requests stay refunded"))
	} else {
		fmt.Fprintln(stdout, common.LogText("this is a preview, nothing was changed; add --apply to reduce the balances and disable the unused codes"))
	}
	return 0
}
