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
