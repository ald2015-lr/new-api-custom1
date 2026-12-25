package service

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/ratio_setting"

	"github.com/joho/godotenv"
)

const inviteCommissionCLIUsage = "usage: new-api invite-commission revoke [--apply]"

// RunInviteCommissionCLI runs "new-api invite-commission revoke", which takes
// back the commissions the present rules would not pay
// (model.RevokeInviteCommissions). Without --apply it only lists them. It runs
// beside the server with the server's environment, and as a node that
// migrates nothing. It returns the exit code.
func RunInviteCommissionCLI(args []string, stdout, stderr io.Writer) int {
	apply := len(args) == 2 && args[1] == "--apply"
	if len(args) == 0 || args[0] != "revoke" || (len(args) != 1 && !apply) {
		fmt.Fprintln(stderr, inviteCommissionCLIUsage)
		return 2
	}
	if err := openDatabasesForCLI(); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}

	revocations, err := model.RevokeInviteCommissions(apply)
	fromWallet := slices.ContainsFunc(revocations, func(revocation model.InviteCommissionRevocation) bool { return revocation.FromWallet > 0 })
	if apply && fromWallet && os.Getenv("BATCH_UPDATE_ENABLED") == "true" {
		wait := time.Duration(common.BatchUpdateInterval+5) * time.Second
		fmt.Fprintln(stdout, common.LogText("waiting %s for the usage the running servers have not booked yet, please do not interrupt", wait))
		time.Sleep(wait)
		err = errors.Join(err, model.ReturnOverdrawnInviteCommissions(revocations))
	}
	fmt.Fprintln(stdout)
	var total model.InviteCommissionRevocation
	amount := func(quota int64) string { return logger.FormatQuota(int(quota)) }
	for _, revocation := range revocations {
		fmt.Fprintln(stdout, common.LogText("inviter %d (%s): %d commissions, %s in total; from the invitation balance %s, from the wallet %s, already spent %s; %d logs",
			revocation.InviterId, revocation.Username, revocation.Count, amount(revocation.Quota), amount(revocation.FromInvite), amount(revocation.FromWallet), amount(revocation.Uncollected), revocation.Logs))
		total.Count += revocation.Count
		total.Quota += revocation.Quota
		total.FromInvite += revocation.FromInvite
		total.FromWallet += revocation.FromWallet
		total.Uncollected += revocation.Uncollected
		total.Logs += revocation.Logs
		total.LogsMissing += revocation.LogsMissing
	}
	fmt.Fprintln(stdout, common.LogText("total: %d inviters, %d commissions, %s; from the invitation balance %s, from the wallet %s, already spent %s; %d logs",
		len(revocations), total.Count, amount(total.Quota), amount(total.FromInvite), amount(total.FromWallet), amount(total.Uncollected), total.Logs))
	if total.LogsMissing > 0 {
		fmt.Fprintln(stdout, common.LogText("%d commissions have no matching log: it was deleted before, or the quota display changed since", total.LogsMissing))
	}
	if err != nil {
		fmt.Fprintln(stderr, common.LogText("stopped at an error: %s; run the same command again to go on", err.Error()))
		return 1
	}
	if apply {
		fmt.Fprintln(stdout, common.LogText("done: the commissions above were taken back and the logs found deleted"))
	} else {
		fmt.Fprintln(stdout, common.LogText("this is a preview, nothing was changed; add --apply to take the commissions back and delete their logs"))
	}
	return 0
}

// openDatabasesForCLI connects a maintenance command to the server's databases
// with the server's environment and stored settings, as a node that migrates
// nothing.
func openDatabasesForCLI() error {
	if err := os.Setenv("NODE_TYPE", "slave"); err != nil {
		return err
	}
	_ = godotenv.Load(".env") // as the server does; a missing file is fine
	// The slow query log would bury what a command prints.
	if os.Getenv("SQL_SLOW_THRESHOLD_MS") == "" {
		if err := os.Setenv("SQL_SLOW_THRESHOLD_MS", "0"); err != nil {
			return err
		}
	}
	common.InitEnv()
	ratio_setting.InitRatioSettings()
	if err := model.InitDB(); err != nil {
		return err
	}
	model.InitOptionMap()
	// InitOptionMap only logs a failed read; a command must not go on with the
	// default settings.
	if err := model.LoadOptionsFromDatabase(); err != nil {
		return err
	}
	if err := model.InitLogDB(); err != nil {
		return err
	}
	return common.InitRedisClient()
}
