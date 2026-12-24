package service

import (
	"context"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"

	"github.com/bytedance/gopkg/util/gopool"
)

// inviteAbuseBanTickInterval is how often the master node checks whether a
// sweep is due and continues a pass that ran out of time; the full sweep
// itself runs every model.InviteAbuseSweepInterval.
const inviteAbuseBanTickInterval = 1 * time.Minute

var inviteAbuseBanOnce sync.Once

// StartInviteAbuseBanTask runs the invite abuse rule's task on the master
// node with a one-minute tick (see model.RunInviteAbuseSweepTask). Beside it,
// once per start, it deletes the logs in which earlier versions told the
// disabled accounts why (model.DeleteInviteAbuseUserLogs): at every start,
// because a node still on such a version may have written more.
func StartInviteAbuseBanTask() {
	inviteAbuseBanOnce.Do(func() {
		if !common.IsMasterNode {
			return
		}
		gopool.Go(func() {
			deleted, err := model.DeleteInviteAbuseUserLogs()
			if err != nil {
				common.SysError(common.LogText("failed to delete the invite abuse ban notices from the user logs: %v", err))
			}
			if deleted > 0 {
				common.SysLog(common.LogText("deleted %d invite abuse ban notices from the user logs", deleted))
			}
		})
		gopool.Go(func() {
			logger.LogInfo(context.Background(), common.LogText("invite abuse ban task started: tick=%s", inviteAbuseBanTickInterval))
			ticker := time.NewTicker(inviteAbuseBanTickInterval)
			defer ticker.Stop()
			model.RunInviteAbuseSweepTask(ticker.C, nil)
		})
	})
}
