package controller

import (
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// manageUserBatchBudget keeps a batch below the 60 seconds after which nginx
// gives up on a request by default; what is left is reported as remaining.
var manageUserBatchBudget = 45 * time.Second

// Reasons why a batch left a requested account unchanged.
const (
	manageUserBatchNotFound  = "not_found"
	manageUserBatchForbidden = "forbidden" // same or higher permission level
	manageUserBatchError     = "error"     // see the server log
)

type manageUserBatchRequest struct {
	Ids           []int  `json:"ids"`
	Action        string `json:"action"`
	IncludeLinked bool   `json:"include_linked"`
}

type manageUserBatchFailure struct {
	Id       int    `json:"id"`
	Username string `json:"username"`
	Reason   string `json:"reason"`
}

type manageUserBatchResult struct {
	Changed       int                      `json:"changed"`        // requested accounts
	LinkedChanged int                      `json:"linked_changed"` // accounts enabled through include_linked
	Unchanged     int                      `json:"unchanged"`      // already had the status
	Failed        []manageUserBatchFailure `json:"failed"`
	Remaining     int                      `json:"remaining"` // not reached within manageUserBatchBudget
}

// ManageUserBatch enables, disables or deletes several accounts on one
// verification, which names every account of the request. Each account is
// authorized, changed and audited on its own, so one that is refused or fails
// leaves the others alone. With include_linked, enabling also covers the
// accounts the invite abuse rule disabled together with the requested ones.
func ManageUserBatch(c *gin.Context) {
	var req manageUserBatchRequest
	if err := common.DecodeJson(c.Request.Body, &req); err != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	// The proof check also validates the ids and the action.
	authorization := requireAdminUserProof(c, service.VerificationScopeAdminUserBatch, service.AdminUserBatchContext{
		UserIDs: req.Ids, Action: req.Action, IncludeLinked: req.IncludeLinked,
	})
	if authorization == nil {
		return
	}
	ids := slices.Clone(req.Ids)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	requested := len(ids)
	if req.IncludeLinked {
		linked, err := model.LinkedInviteAbuseUserIds(ids)
		if err != nil {
			common.ApiError(c, err)
			return
		}
		ids = append(ids, linked...)
	}

	result := manageUserBatchResult{Failed: []manageUserBatchFailure{}}
	deadline := time.Now().Add(manageUserBatchBudget)
	deleted := false
	for i, id := range ids {
		if time.Now().After(deadline) {
			result.Remaining = len(ids) - i
			break
		}
		// Read right before the change: the batch can take a while.
		var user model.User
		if err := model.DB.First(&user, id).Error; err != nil {
			reason := manageUserBatchNotFound
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				reason = manageUserBatchError
				common.SysError(common.LogText("batch %s of user %d failed: %v", req.Action, id, err))
			}
			result.Failed = append(result.Failed, manageUserBatchFailure{Id: id, Reason: reason})
			continue
		}
		if c.GetInt("role") <= user.Role {
			result.Failed = append(result.Failed, manageUserBatchFailure{Id: id, Username: user.Username, Reason: manageUserBatchForbidden})
			continue
		}
		if (req.Action == "enable" && user.Status == common.UserStatusEnabled) || (req.Action == "disable" && user.Status == common.UserStatusDisabled) {
			result.Unchanged++
			continue
		}
		var err error
		if req.Action == "delete" {
			err = deleteUserAccount(c, &user, authorization.Method)
			deleted = deleted || err == nil
		} else {
			err = changeUserStatus(c, &user, req.Action, authorization.Method)
		}
		switch {
		case err != nil:
			common.SysError(common.LogText("batch %s of user %d failed: %v", req.Action, id, err))
			result.Failed = append(result.Failed, manageUserBatchFailure{Id: id, Username: user.Username, Reason: manageUserBatchError})
		case i < requested:
			result.Changed++
		default:
			result.LinkedChanged++
		}
	}
	if deleted {
		reloadAuthzAfterUserDeletion()
	}
	if result.Changed+result.LinkedChanged > 0 {
		markAuditLogged(c) // one entry per account; otherwise the request itself is recorded
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "message": "", "data": result})
}
