package service

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
)

// RunLogIndexCLI runs "new-api log-index", which adds the indexes a large usage
// log table needs (model.BuildLargeLogIndexes). It returns the exit code.
func RunLogIndexCLI(args []string, stdout, stderr io.Writer) int {
	if len(args) != 0 {
		fmt.Fprintln(stderr, "usage: new-api log-index")
		return 2
	}
	if err := openDatabasesForCLI(); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintln(stdout, common.LogText("adding indexes to the usage logs; the site keeps working, and you may close this window"))
	built, err := model.BuildLargeLogIndexes(func(elapsed time.Duration) {
		fmt.Fprintln(stdout, common.LogText("building the indexes for %s", elapsed.Round(time.Second)))
	})
	if err != nil {
		fmt.Fprintln(stderr, common.LogText("stopped at an error: %s; run the same command again to go on", err.Error()))
		return 1
	}
	if len(built) == 0 {
		fmt.Fprintln(stdout, common.LogText("done: the indexes were there already"))
	} else {
		fmt.Fprintln(stdout, common.LogText("done: added %s", strings.Join(built, ", ")))
	}
	return 0
}
