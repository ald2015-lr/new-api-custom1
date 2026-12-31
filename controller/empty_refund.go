package controller

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/gin-gonic/gin"
)

// emptyRefundScanTimeout bounds the search of a user's usage logs.
const emptyRefundScanTimeout = 30 * time.Second

// emptyRefundEnabled answers the request itself while the feature is off.
func emptyRefundEnabled(c *gin.Context) bool {
	if !operation_setting.GetEmptyRefundSetting().Active() {
		common.ApiErrorT(c, "Empty response refunds are turned off")
		return false
	}
	return true
}

// GetEmptyRefundSummary returns the limits and what the user got back so far.
func GetEmptyRefundSummary(c *gin.Context) {
	if !emptyRefundEnabled(c) {
		return
	}
	setting := operation_setting.GetEmptyRefundSetting()
	userId := c.GetInt("id")
	total, err := model.GetEmptyRefundTotals(userId, 0)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	today, err := model.GetEmptyRefundTotals(userId, model.BeijingDayStart(common.GetTimestamp()))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, gin.H{
		"max_days": setting.MaxDays, "start_time": setting.StartTime, "daily_limit": setting.DailyLimitQuota,
		"refund_refused": setting.RefundRefused, "refund_aborted": setting.RefundAborted,
		"today": today, "total": total,
	})
}

// answerEmptyRefundError answers a failed scan or refund.
func answerEmptyRefundError(ctx context.Context, c *gin.Context, err error) {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		common.ApiErrorT(c, "Searching your requests took too long. Choose a shorter period.")
		return
	}
	common.ApiError(c, err)
}

// ScanEmptyRefund lists the requests the user can have refunded now.
func ScanEmptyRefund(c *gin.Context) {
	if !emptyRefundEnabled(c) {
		return
	}
	days, err := strconv.Atoi(c.Query("days"))
	if err != nil || days < 1 || days > operation_setting.GetEmptyRefundSetting().MaxDays {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), emptyRefundScanTimeout)
	defer cancel()
	scan, err := model.ScanEmptyRefund(ctx, c.GetInt("id"), days)
	if err != nil {
		answerEmptyRefundError(ctx, c, err)
		return
	}
	answerEmptyRefundScan(c, scan, scan)
}

// answerEmptyRefundScan answers data with scan in it, or without one when scan
// is nil. Users are not told what else they were charged for and why it is not
// refunded: the site decides that. The field stays for pages of older versions,
// which cannot do without it.
func answerEmptyRefundScan(c *gin.Context, scan *model.EmptyRefundScan, data any) {
	if scan != nil {
		scan.Skipped = map[string]int{}
	}
	common.ApiSuccess(c, data)
}

// CreateEmptyRefund refunds what a scan between the same times finds now if it
// is the sum the user confirmed. Otherwise it refunds nothing and answers the
// new scan.
func CreateEmptyRefund(c *gin.Context) {
	if !emptyRefundEnabled(c) {
		return
	}
	var request struct {
		Since         int64 `json:"since"`
		Until         int64 `json:"until"`
		ExpectedQuota int64 `json:"expected_quota"`
	}
	if err := common.DecodeJson(c.Request.Body, &request); err != nil || request.ExpectedQuota <= 0 || request.Since <= 0 || request.Until < request.Since {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), emptyRefundScanTimeout)
	defer cancel()
	refund, scan, err := model.RefundEmptyResponses(ctx, c.GetInt("id"), request.Since, request.Until, request.ExpectedQuota)
	if err != nil {
		answerEmptyRefundError(ctx, c, err)
		return
	}
	answerEmptyRefundScan(c, scan, gin.H{"refund": refund, "scan": scan})
}

// answerEmptyRefunds answers a page of refunds: the user's own, or with ownerId
// 0 those of everyone that match filter, with the sums of the whole list.
func answerEmptyRefunds(c *gin.Context, ownerId int, filter model.EmptyRefundFilter) {
	pageInfo := logPageQuery(c)
	records, sums, err := model.ListEmptyRefunds(ownerId, filter, pageInfo.GetStartIdx(), pageInfo.GetPageSize())
	if err != nil {
		common.ApiError(c, err)
		return
	}
	pageInfo.SetTotal(int(sums.Site.RefundCount + sums.Imported.RefundCount + sums.Revoked.RefundCount))
	pageInfo.SetItems(records)
	common.ApiSuccess(c, struct {
		*common.PageInfo
		Sums model.EmptyRefundSums `json:"sums"`
	}{pageInfo, sums})
}

// answerEmptyRefundLogs answers a page of the requests of refund :id; userId 0
// reads any user's.
func answerEmptyRefundLogs(c *gin.Context, userId int) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return
	}
	pageInfo := logPageQuery(c)
	logs, total, err := model.ListEmptyRefundLogs(id, userId, pageInfo.GetStartIdx(), pageInfo.GetPageSize())
	if err != nil {
		common.ApiError(c, err)
		return
	}
	pageInfo.SetTotal(int(total))
	pageInfo.SetItems(logs)
	common.ApiSuccess(c, pageInfo)
}

func ListSelfEmptyRefunds(c *gin.Context) {
	if emptyRefundEnabled(c) {
		answerEmptyRefunds(c, c.GetInt("id"), model.EmptyRefundFilter{})
	}
}

func ListSelfEmptyRefundLogs(c *gin.Context) {
	if emptyRefundEnabled(c) {
		answerEmptyRefundLogs(c, c.GetInt("id"))
	}
}

// The administrator's routes work while the feature is off.

// AdminListEmptyRefunds lists everyone's refunds: keyword is a username or a
// user id, user_id names exactly one user, source is one of
// model.EmptyRefundSource*, and days counts back from now.
func AdminListEmptyRefunds(c *gin.Context) {
	filter := model.EmptyRefundFilter{Keyword: c.Query("keyword"), Source: c.Query("source")}
	userId, userErr := strconv.Atoi(c.DefaultQuery("user_id", "0"))
	days, daysErr := strconv.Atoi(c.DefaultQuery("days", "0"))
	known := slices.Contains([]string{"", model.EmptyRefundSourceSite, model.EmptyRefundSourceImported}, filter.Source)
	if userErr != nil || userId < 0 || daysErr != nil || days < 0 || days > 36500 || !known {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return
	}
	filter.UserId = userId
	if days > 0 {
		filter.Since = common.GetTimestamp() - int64(days)*24*60*60
	}
	answerEmptyRefunds(c, 0, filter)
}

func AdminListEmptyRefundLogs(c *gin.Context) {
	answerEmptyRefundLogs(c, 0)
}

func AdminGetEmptyRefundOverview(c *gin.Context) {
	overview, err := model.GetEmptyRefundOverview(common.GetTimestamp())
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if !canSeeSiteTotals(c) {
		for _, users := range [][]model.EmptyRefundTopUser{overview.TopUsers, overview.Site.TopUsers, overview.Site.TopUsers30Days, overview.Imported.TopUsers} {
			for i := range users {
				users[i].UsedBeforeRefunds = nil
			}
		}
	}
	common.ApiSuccess(c, overview)
}

// AdminRevokeEmptyRefund takes a refund back from the user's wallet.
func AdminRevokeEmptyRefund(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return
	}
	refund, err := model.RevokeEmptyRefund(id, c.GetInt("id"), c.GetInt("role"))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	quota := logger.FormatQuota(int(refund.Quota))
	recordManageAuditFor(c, refund.UserId, "empty_refund.revoke", map[string]any{"id": refund.Id, "user_id": refund.UserId, "quota": quota})
	model.RecordLog(refund.UserId, model.LogTypeRefund, common.NewMessage("An administrator took back the refund of {{quota}} for requests without output", map[string]any{"quota": quota}))
	common.ApiSuccess(c, nil)
}
