package service

import (
	"fmt"
	"io"
	"regexp"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
)

const emptyRefundCLIUsage = "usage: new-api empty-refund import|take-back <database of the old refund site> [--apply]"

// mysqlDatabaseName is what the old refund site accepts as its database name.
var mysqlDatabaseName = regexp.MustCompile(`^[A-Za-z0-9_$-]{1,64}$`)

// RunEmptyRefundCLI runs "new-api empty-refund import", which copies the
// refunds of the old refund site (model.ImportEmptyRefunds), and "new-api
// empty-refund take-back", which takes back what this site refunded for the
// same requests (model.TakeBackTwicePaidEmptyRefunds). Without --apply they
// only count. It returns the exit code.
func RunEmptyRefundCLI(args []string, stdout, stderr io.Writer) int {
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
