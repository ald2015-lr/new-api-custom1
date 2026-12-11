/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
package controller

import (
	"errors"
	"slices"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/fingerprint"

	"github.com/gin-gonic/gin"
)

// errFingerprintModelsInternal answers a failure that is not a console
// message; its text stays in the server log.
var errFingerprintModelsInternal = common.NewMessage("Internal Server Error!")

// ListFingerprintPublicModels answers GET /api/fingerprints/models (behind
// FingerprintPublicStatus): the status summary of every enabled audit
// target for root, and for any other user of the names audited through a
// group the user can use and that serves the name there. A verdict covers
// only the channels of the target's audit group, so a name the user can
// call only through other groups is left out. A summary names no channel,
// cost, batch, key, group or run, and an error that is not a console
// message (a database error names tables) is answered as
// errFingerprintModelsInternal.
func ListFingerprintPublicModels(c *gin.Context) {
	items, at, err := fingerprint.PublicModelSummaries(fingerprintNow())
	if err == nil && c.GetInt("role") < common.RoleRootUser {
		var user *model.UserBase
		if user, err = model.GetUserCache(c.GetInt("id")); err == nil {
			usable := service.GetUserUsableGroups(user.Group)
			served := map[string][]string{}
			items = slices.DeleteFunc(items, func(item fingerprint.PublicModelSummary) bool {
				if _, ok := usable[item.AuditGroup]; !ok {
					return true
				}
				names, ok := served[item.AuditGroup]
				if !ok {
					names = model.GetGroupEnabledModelsCached(item.AuditGroup)
					served[item.AuditGroup] = names
				}
				return !slices.Contains(names, item.Name)
			})
		}
	}
	if err != nil {
		var message *common.Message
		if !errors.As(err, &message) {
			common.SysError(common.LogText("fingerprint model summaries failed: %v", err))
			message = errFingerprintModelsInternal
		}
		common.ApiError(c, message)
		return
	}
	common.ApiSuccess(c, gin.H{"generated_at": at, "items": items})
}
