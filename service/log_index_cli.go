package service

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
)

// RunLogIndexCLI runs "new-api log-index", which builds the indexes that large
// tables of usage logs and dashboard data need (model.BuildLargeIndexes).
// Without --apply it only says what they cost. It returns the exit code.
func RunLogIndexCLI(args []string, stdout, stderr io.Writer) int {
	apply := len(args) == 1 && args[0] == "--apply"
	if len(args) != 0 && !apply {
		fmt.Fprintln(stderr, "usage: new-api log-index [--apply]")
		return 2
	}
	if err := openDatabasesForCLI(); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	plan, err := model.PlanLargeIndexes()
	if err == nil && len(plan.Missing)+len(plan.Outdated) == 0 {
		fmt.Fprintln(stdout, common.LogText("done: all indexes are there"))
		return 0
	}
	if err == nil {
		fmt.Fprintln(stdout, common.LogText("about %d usage logs and %d rows of dashboard data", plan.Logs, plan.QuotaData))
		if len(plan.Missing) > 0 {
			fmt.Fprintln(stdout, common.LogText("indexes to add: %s", strings.Join(plan.Missing, ", ")))
		}
		if len(plan.Outdated) > 0 {
			fmt.Fprintln(stdout, common.LogText("indexes to build again with more columns, each beside the old one until it is ready: %s", strings.Join(plan.Outdated, ", ")))
		}
		fmt.Fprintln(stdout, common.LogText("the tables grow by about %d MB; keep %d MB of the database's disk free while the indexes are built; it takes about %d minutes, longer on a slow disk",
			plan.Bytes>>20, plan.Free>>20, int(plan.Time.Minutes())+1))
		if !apply {
			fmt.Fprintln(stdout, common.LogText("nothing was changed; add --apply to build them"))
			return 0
		}
		fmt.Fprintln(stdout, common.LogText("the site keeps working; if this stops, run the same command again to go on"))
		err = model.BuildLargeIndexes(func(name string) {
			fmt.Fprintln(stdout, common.LogText("building %s", name))
		}, func(elapsed time.Duration) {
			fmt.Fprintln(stdout, common.LogText("still building, %s so far", elapsed.Round(time.Second)))
		}, func(query string, elapsed time.Duration) {
			fmt.Fprintln(stdout, common.LogText("waiting for a query that uses the same table since %s: %s", elapsed, query))
		})
	}
	if err != nil {
		fmt.Fprintln(stderr, common.LogText("stopped at an error: %s; run the same command again to go on", err.Error()))
		return 1
	}
	fmt.Fprintln(stdout, common.LogText("done: all indexes are there"))
	return 0
}

// RunLogIpClearCLI runs "new-api log-ip-clear", which removes the addresses that
// the site recorded for root from the usage logs (model.ClearSiteIps). An older
// version would show them to everybody who sees the logs. Without --apply it only
// says how many logs have an address. It returns the exit code.
func RunLogIpClearCLI(args []string, stdout, stderr io.Writer) int {
	apply := len(args) == 1 && args[0] == "--apply"
	if len(args) != 0 && !apply {
		fmt.Fprintln(stderr, "usage: new-api log-ip-clear [--apply]")
		return 2
	}
	if err := openDatabasesForCLI(); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if common.UserIpRecordEnabled {
		// The servers would go on writing them.
		fmt.Fprintln(stderr, common.LogText("the site still records IP addresses: switch it off in the log settings, wait 10 seconds and run this again"))
		return 1
	}
	if !apply {
		count, err := model.CountLogIps()
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		fmt.Fprintln(stdout, common.LogText("%d usage logs have an IP address; nothing was changed; add --apply to remove those that the site recorded, those of users who show IP addresses in their own logs stay", count))
		return 0
	}
	fmt.Fprintln(stdout, common.LogText("the site keeps working; if this stops, run the same command again to go on"))
	var cleared int64
	told := time.Now()
	err := model.ClearSiteIps(func(looked int64, sum int64) {
		if cleared = sum; time.Since(told) >= 5*time.Second {
			told = time.Now()
			fmt.Fprintln(stdout, common.LogText("looked at %d usage logs so far, removed %d IP addresses", looked, cleared))
		}
	})
	if err != nil {
		fmt.Fprintln(stderr, common.LogText("stopped at an error: %s; run the same command again to go on", err.Error()))
		return 1
	}
	fmt.Fprintln(stdout, common.LogText("done: %d IP addresses were removed from the usage logs", cleared))
	return 0
}
