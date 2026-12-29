package service

import (
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"

	"github.com/shopspring/decimal"
)

const outageRefundCLIUsage = `usage: new-api outage-refund --model <start of the model names> --from "2006-01-02 15:04" --to "2006-01-02 15:04" [--bonus <dollars per user>] [--include-failed] [--apply]
times are Beijing time`

// maxOutageWindow bounds the times of one command: a typo in a date must not
// refund months.
const maxOutageWindow = 7 * 24 * time.Hour

// RunOutageRefundCLI runs "new-api outage-refund", which gives back what
// requests cost during a service failure and compensates their users
// (model.RefundOutage). Without --apply it only lists them. It returns the exit
// code.
func RunOutageRefundCLI(args []string, stdout, stderr io.Writer) int {
	common.SetLogLanguage(os.Getenv("DEFAULT_LANGUAGE")) // the server does it in InitEnv
	flags := flag.NewFlagSet("outage-refund", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	modelPrefix := flags.String("model", "", "")
	from := flags.String("from", "", "")
	to := flags.String("to", "", "")
	bonus := flags.String("bonus", "0", "")
	includeFailed := flags.Bool("include-failed", false, "")
	apply := flags.Bool("apply", false, "")
	beijing := time.FixedZone("UTC+8", 8*60*60)
	err := flags.Parse(args)
	since, sinceErr := time.ParseInLocation("2006-01-02 15:04", *from, beijing)
	until, untilErr := time.ParseInLocation("2006-01-02 15:04", *to, beijing)
	dollars, bonusErr := decimal.NewFromString(*bonus)
	if err != nil || flags.NArg() > 0 || strings.TrimSpace(*modelPrefix) == "" || sinceErr != nil || untilErr != nil || bonusErr != nil || dollars.IsNegative() {
		fmt.Fprintln(stderr, outageRefundCLIUsage)
		return 2
	}
	if !until.After(since) || until.Sub(since) > maxOutageWindow || until.After(time.Now()) {
		fmt.Fprintln(stderr, common.LogText("the end must be after the start, in the past and at most %d days after the start", int(maxOutageWindow.Hours()/24)))
		return 2
	}
	if err := openDatabasesForCLI(); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	bonusQuota, err := common.WalletQuotaFromDecimalStrict(dollars.Mul(decimal.NewFromFloat(common.QuotaPerUnit)))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}

	formatQuota := func(quota int64) string { return logger.FormatQuota(int(quota)) }
	fmt.Fprintln(stdout, common.LogText("searching the requests to %s… from %s to %s Beijing time", *modelPrefix, *from, *to))
	fmt.Fprintln(stdout)
	result, err := model.RefundOutage(model.OutageRefundSpec{ModelPrefix: *modelPrefix, Since: since.Unix(), Until: until.Unix(), Bonus: int64(bonusQuota), IncludeFailed: *includeFailed}, *apply,
		func(user model.OutageRefundUser) {
			fmt.Fprintln(stdout, common.LogText("user %d (%s): %d requests, %s back; compensation %s", user.UserId, user.Username, user.LogCount, formatQuota(user.Quota+user.SubscriptionQuota), formatQuota(user.Bonus)))
		})
	fmt.Fprintln(stdout)
	for _, name := range slices.Sorted(maps.Keys(result.Models)) {
		fmt.Fprintln(stdout, common.LogText("model %s: %d charged requests", name, result.Models[name]))
	}
	fmt.Fprintln(stdout, common.LogText("refund: %d requests, %s", result.LogCount, formatQuota(result.Quota+result.SubscriptionQuota)))
	if result.SubscriptionQuota > 0 {
		fmt.Fprintln(stdout, common.LogText("  of it, %s goes back to subscriptions and the rest to the balance", formatQuota(result.SubscriptionQuota)))
	}
	fmt.Fprintln(stdout, common.LogText("compensation: %d users, %s", result.Compensated, formatQuota(result.Bonus)))
	fmt.Fprintln(stdout, common.LogText("total: %d users, %s", result.Users, formatQuota(result.Quota+result.SubscriptionQuota+result.Bonus)))
	for _, note := range []struct {
		count int
		text  string
	}{
		{result.CompensatedBefore, "no compensation: %d users had one for a time that overlaps, for whichever models"},
		{result.RefundedBefore, "left out: %d requests that were refunded before"},
		{result.Tasks, "left out: %d requests for videos, images or music that run as tasks"},
		{result.SubscriptionOver, "left out: %d requests paid by a subscription that ended or was reset since"},
		{result.Blocked, "left out: %d users who are disabled or deleted"},
		{result.FailedOnly, "%d more users only had failed requests, which cost nothing; --include-failed compensates them too"},
	} {
		if note.count > 0 {
			fmt.Fprintln(stdout, common.LogText(note.text, note.count))
		}
	}
	if !constant.ErrorLogEnabled {
		fmt.Fprintln(stdout, common.LogText("failed requests are not logged here (ERROR_LOG_ENABLED is off), so users who only had failed requests are not known"))
	}
	if err != nil {
		fmt.Fprintln(stderr, common.LogText("stopped at an error: %s; run the same command again to go on", err.Error()))
		return 1
	}
	if *apply {
		fmt.Fprintln(stdout, common.LogText("done: nobody gets this twice when the command runs again"))
	} else {
		fmt.Fprintln(stdout, common.LogText("this is a preview, nothing was changed; add --apply to refund"))
	}
	return 0
}
