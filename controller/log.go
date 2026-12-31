package controller

import (
	"errors"
	"net/http"
	"net/netip"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/gin-gonic/gin"
)

// logFilterFromQuery reads the log search shared by the log list and the log
// export. Username and channel are read only for administrators; an
// administrator without billing:read never sees recharge rows. The address is
// read only for root: others would learn from the number of matches where a user
// calls from, although they see no address.
func logFilterFromQuery(c *gin.Context, admin bool) model.LogFilter {
	logType, _ := strconv.Atoi(c.Query("type"))
	startTimestamp, _ := strconv.ParseInt(c.Query("start_timestamp"), 10, 64)
	endTimestamp, _ := strconv.ParseInt(c.Query("end_timestamp"), 10, 64)
	filter := model.LogFilter{
		Type:              logType,
		StartTimestamp:    startTimestamp,
		EndTimestamp:      endTimestamp,
		ModelName:         c.Query("model_name"),
		TokenName:         c.Query("token_name"),
		Group:             c.Query("group"),
		RequestId:         c.Query("request_id"),
		UpstreamRequestId: c.Query("upstream_request_id"),
	}
	if admin {
		filter.Username = c.Query("username")
		filter.Channel, _ = strconv.Atoi(c.Query("channel"))
		if !authz.Can(c.GetInt("id"), c.GetInt("role"), authz.BillingRead) {
			filter.ExcludeTypes = model.RechargeLogTypes
		}
		if c.GetInt("role") >= common.RoleRootUser {
			filter.Ip = c.Query("ip")
		}
	}
	return filter
}

// allLogsFilter is logFilterFromQuery for the logs of all users. When ok is false
// the request has been answered.
func allLogsFilter(c *gin.Context) (filter model.LogFilter, ok bool) {
	filter = logFilterFromQuery(c, true)
	if filter.Ip != "" {
		// Root has the networks from the lists of a user's addresses.
		network := model.IPNetwork(filter.Ip)
		if network == "" {
			common.ApiErrorT(c, "Enter a valid IP address")
			return filter, false
		}
		if ip, err := netip.ParseAddr(strings.TrimSpace(filter.Ip)); err == nil {
			filter.Ip = ip.Unmap().String()
		} else {
			filter.Ip = network
		}
	}
	return filter, true
}

// allLogsFormat returns what shapes the logs of all users for the caller.
func allLogsFormat(c *gin.Context) func([]*model.Log) {
	if c.GetInt("role") >= common.RoleRootUser {
		return model.FormatRootLogs
	}
	return model.AdminLogFormat(canViewUpstreamDiagnostics(c), authz.Can(c.GetInt("id"), c.GetInt("role"), authz.RequestDetailRead))
}

// canViewUpstreamDiagnostics reports whether the caller sees the operational
// detail that was root only (root_info of logs, tasks and audit rows, and the
// node and token dimensions of the flow data): root, and admins holding
// ops:read.
func canViewUpstreamDiagnostics(c *gin.Context) bool {
	return authz.Can(c.GetInt("id"), c.GetInt("role"), authz.OpsRead)
}

// canSeeSiteTotals reports whether the caller sees what all users used together
// (log_totals:read): root, and administrators whom root granted it. For any
// other administrator the answers leave out, as unknown and not as 0, what adds
// up to it: what each channel, user and model used and how many requests it had.
func canSeeSiteTotals(c *gin.Context) bool {
	return authz.Can(c.GetInt("id"), c.GetInt("role"), authz.LogTotalsRead)
}

// limitLogTimeRange returns the start of a log or dashboard search kept within
// the longest log time range. A missing start reaches back the whole range, and
// time after now does not count toward it. A page that stays open goes on asking
// with the start it began with, which slowly falls out of the range.
func limitLogTimeRange(startTimestamp int64, endTimestamp int64) (int64, error) {
	maxRange := operation_setting.GetLogSetting().MaxRangeSeconds()
	end := common.GetTimestamp()
	if endTimestamp != 0 {
		end = min(end, endTimestamp)
	}
	const pageOpen = 60 * 60
	if startTimestamp == 0 || end-startTimestamp > maxRange && end-startTimestamp <= maxRange+pageOpen {
		return end - maxRange, nil
	}
	if end-startTimestamp > maxRange {
		return 0, common.NewMessage("The time range cannot exceed {{days}} days", map[string]any{"days": maxRange / (24 * 60 * 60)})
	}
	return startTimestamp, nil
}

// logPage is a page of the usage-log list. The list counts at most
// model.LogCountCap matching logs: TotalCapped reports that more match than
// Total, which is then the cap, and that pages go on past it. RejectTexts are
// the administrator's texts for the reject codes of the logs; the key is left
// out while none is set.
type logPage struct {
	*common.PageInfo
	TotalCapped bool                                       `json:"total_capped"`
	RejectTexts map[string]operation_setting.LogRejectText `json:"reject_texts,omitempty"`
}

func newLogPage(pageInfo *common.PageInfo, totalCapped bool) logPage {
	return logPage{PageInfo: pageInfo, TotalCapped: totalCapped, RejectTexts: operation_setting.GetLogSetting().RejectTexts}
}

// logPageQuery is common.GetPageQuery for the usage-log lists, with a page or
// page size below 1 read as the default. GetPageQuery keeps a negative
// page_size, and a list query with it has no LIMIT: one request would answer
// every matching log.
func logPageQuery(c *gin.Context) *common.PageInfo {
	pageInfo := common.GetPageQuery(c)
	if pageInfo.Page < 1 {
		pageInfo.Page = 1
	}
	if pageInfo.PageSize < 1 {
		pageInfo.PageSize = common.ItemsPerPage
	}
	return pageInfo
}

// answerUsageError answers a failed read of logs, statistics or usage data. The
// web console asks again after an ordinary failure, but not after a 400.
func answerUsageError(c *gin.Context, err error) {
	status := http.StatusOK
	if errors.Is(err, model.ErrLogSearchTooLong) || errors.Is(err, model.ErrQuotaDataTooLong) {
		status = http.StatusBadRequest
	}
	common.ApiErrorStatus(c, status, err)
}

// logSearchPage is a page of the usage-log list as the web console asks for it
// (fast=1): without a total, and after a few seconds with what was found so far.
// Next, as the parameter cursor, goes on after these logs; it is empty when no
// older log matches. SearchedTo is set when the time was up before the page was
// full: no log before it was searched yet.
type logSearchPage struct {
	Page        int                                        `json:"page"`
	PageSize    int                                        `json:"page_size"`
	Items       []*model.Log                               `json:"items"`
	Next        string                                     `json:"next"`
	SearchedTo  int64                                      `json:"searched_to"`
	RejectTexts map[string]operation_setting.LogRejectText `json:"reject_texts,omitempty"`
}

// answerLogSearch answers the requests of the web console for a page of the
// usage-log list (fast=1) and for its total (count=only), of all logs or of the
// caller's own. It returns false for every other request.
func answerLogSearch(c *gin.Context, all bool, filter model.LogFilter) bool {
	pageInfo := logPageQuery(c)
	search := model.LogSearch{Filter: filter, UserId: c.GetInt("id"), All: all, Viewer: c.GetInt("id"), Position: c.Query("cursor"), Skip: pageInfo.GetStartIdx(), Num: pageInfo.PageSize}
	if c.Query("count") == "only" {
		total, atLeast, err := model.CountLogs(c.Request.Context(), search)
		if err != nil {
			answerLogSearchError(c, all, err)
			return true
		}
		common.ApiSuccess(c, gin.H{"total": total, "total_capped": atLeast})
		return true
	}
	if c.Query("fast") == "" {
		return false
	}
	// How many logs a page still lacks that was searched in part.
	if missing, err := strconv.Atoi(c.Query("limit")); err == nil && missing > 0 {
		search.Num = min(missing, pageInfo.PageSize)
	}
	search.FirstNumber = pageInfo.GetStartIdx() + pageInfo.PageSize - search.Num
	found, err := model.SearchLogs(c.Request.Context(), search)
	if err != nil {
		answerLogSearchError(c, all, err)
		return true
	}
	if all {
		allLogsFormat(c)(found.Logs)
	}
	common.ApiSuccess(c, logSearchPage{
		Page: pageInfo.Page, PageSize: pageInfo.PageSize, Items: found.Logs, Next: found.Next, SearchedTo: found.SearchedTo,
		RejectTexts: operation_setting.GetLogSetting().RejectTexts,
	})
	return true
}

// answerLogSearchError answers a failed search. A user does not see what the
// database said. A browser that gave up reads no answer.
func answerLogSearchError(c *gin.Context, all bool, err error) {
	if c.Request.Context().Err() != nil {
		return
	}
	var message *common.Message
	if !all && !errors.As(err, &message) {
		common.SysError(common.LogText("failed to search user logs: %s", err.Error()))
		err = common.NewMessage("Failed to query logs")
	}
	answerUsageError(c, err)
}

func GetAllLogs(c *gin.Context) {
	filter, ok := allLogsFilter(c)
	if !ok || answerLogSearch(c, true, filter) {
		return
	}
	pageInfo := logPageQuery(c)
	logs, total, totalCapped, err := model.GetAllLogs(filter, pageInfo.GetStartIdx(), pageInfo.GetPageSize())
	if err != nil {
		answerUsageError(c, err)
		return
	}
	allLogsFormat(c)(logs)
	pageInfo.SetTotal(int(total))
	pageInfo.SetItems(logs)
	common.ApiSuccess(c, newLogPage(pageInfo, totalCapped))
	return
}

func GetUserLogs(c *gin.Context) {
	filter := logFilterFromQuery(c, false)
	if c.GetInt("role") < common.RoleAdminUser {
		startTimestamp, err := limitLogTimeRange(filter.StartTimestamp, filter.EndTimestamp)
		if err != nil {
			common.ApiError(c, err)
			return
		}
		filter.StartTimestamp = startTimestamp
	}
	if answerLogSearch(c, false, filter) {
		return
	}
	pageInfo := logPageQuery(c)
	logs, total, totalCapped, err := model.GetUserLogs(c.GetInt("id"), filter, pageInfo.GetStartIdx(), pageInfo.GetPageSize())
	if err != nil {
		answerUsageError(c, err)
		return
	}
	pageInfo.SetTotal(int(total))
	pageInfo.SetItems(logs)
	common.ApiSuccess(c, newLogPage(pageInfo, totalCapped))
	return
}

// ExportAllLogs streams every user's logs matching the search.
func ExportAllLogs(c *gin.Context) {
	exportLogs(c, true)
}

// ExportUserLogs streams the caller's own logs matching the search.
func ExportUserLogs(c *gin.Context) {
	if c.GetInt("role") < common.RoleAdminUser && !operation_setting.GetLogSetting().UserExportEnabled {
		common.ApiErrorT(c, "Log export is disabled")
		return
	}
	exportLogs(c, false)
}

// exportLogs writes one JSON log per line, newest first, and ends with an API
// response object: success with the log count and the administrator's texts for
// reject codes (as in logPage), or the failure. Each user runs
// one export at a time, and every export stays within the longest log time
// range. An administrator who may not see the totals of the site gets costs and
// tokens only of one user's logs.
func exportLogs(c *gin.Context, all bool) {
	filter := logFilterFromQuery(c, false)
	if all {
		var ok bool
		if filter, ok = allLogsFilter(c); !ok {
			return
		}
	}
	startTimestamp, err := limitLogTimeRange(filter.StartTimestamp, filter.EndTimestamp)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	filter.StartTimestamp = startTimestamp

	userId := c.GetInt("id")
	release, ok, err := service.AcquireLogExportLock(userId)
	if err != nil {
		common.SysError(common.LogText("failed to lock log export: %s", err.Error()))
		common.ApiErrorT(c, "Failed to export logs")
		return
	}
	if !ok {
		common.ApiErrorT(c, "Another log export is running. Try again after it finishes.")
		return
	}
	defer release()

	c.Header("Content-Type", "application/x-ndjson; charset=utf-8")
	c.Header("Cache-Control", "no-store")
	c.Header("X-Accel-Buffering", "no")
	c.Status(http.StatusOK)

	withUsage := !all || filter.OneUser() || canSeeSiteTotals(c)
	count := 0
	writeLog := func(log *model.Log) error {
		var row any = log
		if !withUsage {
			row = log.WithoutUsage()
		}
		line, err := common.Marshal(row)
		if err != nil {
			return err
		}
		if _, err := c.Writer.Write(append(line, '\n')); err != nil {
			return err
		}
		count++
		return nil
	}
	ctx := c.Request.Context()
	if all {
		err = model.StreamAllLogs(ctx, filter, allLogsFormat(c), writeLog)
	} else {
		err = model.StreamUserLogs(ctx, userId, filter, writeLog)
	}
	if ctx.Err() != nil {
		return
	}
	// The status is already sent, so the result object becomes the last line.
	if err != nil {
		common.SysError(common.LogText("failed to export logs: %s", err.Error()))
		if errors.Is(err, model.ErrLogSearchTooLong) {
			common.ApiError(c, err)
			return
		}
		common.ApiErrorT(c, "Failed to export logs")
		return
	}
	result := gin.H{"count": count}
	if texts := operation_setting.GetLogSetting().RejectTexts; len(texts) > 0 {
		result["reject_texts"] = texts
	}
	common.ApiSuccess(c, result)
}

// Deprecated: SearchAllLogs 已废弃，前端未使用该接口。
func SearchAllLogs(c *gin.Context) {
	common.ApiErrorT(c, "This API is deprecated")
}

// Deprecated: SearchUserLogs 已废弃，前端未使用该接口。
func SearchUserLogs(c *gin.Context) {
	common.ApiErrorT(c, "This API is deprecated")
}

func GetLogByKey(c *gin.Context) {
	tokenId := c.GetInt("token_id")
	if tokenId == 0 {
		common.ApiErrorI18n(c, i18n.MsgTokenInvalid)
		return
	}
	logs, err := model.GetLogByTokenId(tokenId)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	c.JSON(200, gin.H{
		"success": true,
		"message": "",
		"data":    logs,
	})
}

// answerLogSum answers a request of the web console for the statistics of the
// logs (fast=1), and returns false for any other. After a few seconds it answers
// with the quota of the part it got through, like logSearchPage; the console adds
// up the parts. The requests and tokens of the last minute come with the first.
func answerLogSum(c *gin.Context, all bool, filter model.LogFilter) bool {
	if c.Query("fast") == "" {
		return false
	}
	ctx := c.Request.Context()
	search := model.LogSearch{Filter: filter, UserId: c.GetInt("id"), All: all, Viewer: c.GetInt("id"), Position: c.Query("cursor")}
	sum, err := model.SumLogs(ctx, search)
	var rates model.Stat
	if err == nil && search.Position == "" {
		rates, err = model.SumLogRates(ctx, search)
	}
	if err != nil {
		answerLogSearchError(c, all, err)
		return true
	}
	common.ApiSuccess(c, gin.H{"quota": sum.Quota, "rpm": rates.Rpm, "tpm": rates.Tpm, "next": sum.Next, "searched_to": sum.SearchedTo})
	return true
}

func GetLogsStat(c *gin.Context) {
	filter, ok := allLogsFilter(c)
	if !ok {
		return
	}
	filter.RequestId, filter.UpstreamRequestId = "", "" // the statistics are not about one request
	if answerLogSum(c, true, filter) {
		return
	}
	stat, err := model.SumUsedQuota(0, filter)
	if err != nil {
		answerUsageError(c, err)
		return
	}
	//tokenNum := model.SumUsedToken(logType, startTimestamp, endTimestamp, modelName, username, "")
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data": gin.H{
			"quota": stat.Quota,
			"rpm":   stat.Rpm,
			"tpm":   stat.Tpm,
		},
	})
	return
}

func GetLogsSelfStat(c *gin.Context) {
	startTimestamp, _ := strconv.ParseInt(c.Query("start_timestamp"), 10, 64)
	endTimestamp, _ := strconv.ParseInt(c.Query("end_timestamp"), 10, 64)
	if c.GetInt("role") < common.RoleAdminUser {
		var err error
		if startTimestamp, err = limitLogTimeRange(startTimestamp, endTimestamp); err != nil {
			common.ApiError(c, err)
			return
		}
	}
	tokenName := c.Query("token_name")
	modelName := c.Query("model_name")
	channel, _ := strconv.Atoi(c.Query("channel"))
	group := c.Query("group")
	filter := model.LogFilter{StartTimestamp: startTimestamp, EndTimestamp: endTimestamp, TokenName: tokenName, ModelName: modelName, Channel: channel, Group: group}
	userId := c.GetInt("id")
	if userId <= 0 {
		// 0 would be all users.
		common.ApiErrorT(c, "Invalid user ID")
		return
	}
	if answerLogSum(c, false, filter) {
		return
	}
	stat, err := model.SumUsedQuota(userId, filter)
	if err != nil {
		answerUsageError(c, err)
		return
	}
	common.ApiSuccess(c, stat)
}
