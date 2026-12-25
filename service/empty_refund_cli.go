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

const emptyRefundCLIUsage = "usage: new-api empty-refund import <database of the old refund site> [--apply]"

// mysqlDatabaseName is what the old refund site accepts as its database name.
var mysqlDatabaseName = regexp.MustCompile(`^[A-Za-z0-9_$-]{1,64}$`)

// RunEmptyRefundCLI runs "new-api empty-refund import", which copies the
// refunds of the old refund site (model.ImportEmptyRefunds). Without --apply
// it only counts them. It returns the exit code.
func RunEmptyRefundCLI(args []string, stdout, stderr io.Writer) int {
	apply := len(args) == 3 && args[2] == "--apply"
	if len(args) < 2 || args[0] != "import" || !mysqlDatabaseName.MatchString(args[1]) || (len(args) != 2 && !apply) {
		fmt.Fprintln(stderr, emptyRefundCLIUsage)
		return 2
	}
	if err := openDatabasesForCLI(); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}

	var printed time.Time
	result, err := model.ImportEmptyRefunds(args[1], apply, func(imported bool, done, total int) {
		if done < total && time.Since(printed) < 3*time.Second {
			return
		}
		printed = time.Now()
		if imported {
			fmt.Fprintln(stdout, common.LogText("importing the refunds of the old site: %d of %d", done, total))
		} else {
			fmt.Fprintln(stdout, common.LogText("counting the refunds of the old site: %d of %d", done, total))
		}
	})
	fmt.Fprintln(stdout)
	if result.Foreign > 0 {
		fmt.Fprintln(stderr, common.LogText("nothing was imported: the log ids of %d requests do not fit the usage logs here, so the old site did not serve the logs of this gateway, or they were moved; instead, set the start time to the moment you stopped the old site", result.Foreign))
		return 1
	}
	fmt.Fprintln(stdout, common.LogText("new refunds: %d with %d requests, %s in total; imported before: %d, of which taken back on the old site since: %d",
		result.Refunds, result.Logs, logger.FormatQuota(int(result.Quota)), result.Existing, result.Revoked))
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
