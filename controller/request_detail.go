package controller

import (
	"net/http"
	"strconv"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"

	"github.com/gin-gonic/gin"
)

// ListRequestDetailUsers returns the users whose requests are recorded, or were
// and still have records, as far as the caller may see them.
func ListRequestDetailUsers(c *gin.Context) {
	states, err := model.GetRequestDetailUsers(c.Request.Context(), c.GetInt("role"))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, states)
}

// UpdateRequestDetailUser switches the detailed logs of a user on or off.
func UpdateRequestDetailUser(c *gin.Context) {
	userId, err := strconv.Atoi(c.Param("id"))
	var request struct {
		Enabled *bool `json:"enabled"`
	}
	if err != nil || userId <= 0 || common.DecodeJson(c.Request.Body, &request) != nil || request.Enabled == nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if err := model.SetRequestDetail(userId, *request.Enabled); err != nil {
		common.ApiError(c, err)
		return
	}
	state, err := model.GetRequestDetailUser(c.Request.Context(), userId)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	action := "user.request_detail_off"
	if *request.Enabled {
		action = "user.request_detail_on"
	}
	recordManageAuditFor(c, userId, action, map[string]any{"username": state.Username, "id": userId})
	common.ApiSuccess(c, state)
}

// DeleteRequestDetails deletes the records of a user. Whether he is recorded
// stays as it is.
func DeleteRequestDetails(c *gin.Context) {
	userId, err := strconv.Atoi(c.Param("id"))
	if err != nil || userId <= 0 {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	state, err := model.GetRequestDetailUser(c.Request.Context(), userId)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	deleted, err := model.DeleteRequestDetails(userId)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	recordManageAuditFor(c, userId, "user.request_detail_delete", map[string]any{"username": state.Username, "id": userId, "count": deleted})
	common.ApiSuccess(c, gin.H{"deleted": deleted})
}

// ListRequestDetails returns a page of the records of a user, without what was
// sent.
func ListRequestDetails(c *gin.Context) {
	userId, err := strconv.Atoi(c.Query("user_id"))
	if err != nil || userId <= 0 {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	filter := model.RequestDetailFilter{UserId: userId, Limit: 50, Model: c.Query("model"), Status: c.Query("status")}
	filter.Before, _ = strconv.ParseInt(c.Query("before"), 10, 64)
	if limit, err := strconv.Atoi(c.Query("limit")); err == nil && limit > 0 {
		filter.Limit = min(limit, 100)
	}
	records, next, err := model.GetRequestDetails(c.Request.Context(), c.GetInt("role"), filter)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, gin.H{"items": records, "next": next})
}

// GetRequestDetail returns one record with what was sent.
func GetRequestDetail(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	answerRequestDetail(c, id, "")
}

// GetRequestDetailByRequest is GetRequestDetail for the request of a usage log.
func GetRequestDetailByRequest(c *gin.Context) {
	answerRequestDetail(c, 0, c.Param("request_id"))
}

func answerRequestDetail(c *gin.Context, id int64, requestId string) {
	record, err := model.GetRequestDetail(c.Request.Context(), c.GetInt("role"), id, requestId)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if record == nil {
		common.ApiErrorStatus(c, http.StatusNotFound, common.NewMessage("This request has no detailed log. It may have been deleted"))
		return
	}
	common.ApiSuccess(c, record)
}
