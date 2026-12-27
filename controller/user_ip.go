package controller

import (
	"strconv"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"

	"github.com/gin-gonic/gin"
)

// userIpDays reads for how many days the caller wants a report.
func userIpDays(c *gin.Context) int {
	const usual = 30
	if days, err := strconv.Atoi(c.Query("days")); err == nil && days >= 1 && days <= common.MaxUserIpRecordDays {
		return days
	}
	return usual
}

// GetUserIps tells root from which addresses a user called the API.
func GetUserIps(c *gin.Context) {
	userId, err := strconv.Atoi(c.Param("id"))
	if err != nil || userId <= 0 {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	order := model.UserIpsByLastUse
	if c.Query("sort") == "quota" {
		order = model.UserIpsBySpending
	}
	report, err := model.GetUserIps(c.Request.Context(), userId, userIpDays(c), order)
	if err != nil {
		answerUsageError(c, err)
		return
	}
	common.ApiSuccess(c, report)
}

// GetIpUsers tells root which users called the API from an address.
func GetIpUsers(c *gin.Context) {
	ip := model.IPNetwork(c.Query("ip"))
	if ip == "" {
		common.ApiErrorT(c, "Enter a valid IP address")
		return
	}
	report, err := model.GetIpUsers(c.Request.Context(), ip, userIpDays(c))
	if err != nil {
		answerUsageError(c, err)
		return
	}
	common.ApiSuccess(c, report)
}
