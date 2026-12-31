package middleware

import (
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/logger"
	pluginruntime "github.com/QuantumNous/new-api/pkg/jsplugin"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
)

func abortWithOpenAiMessage(c *gin.Context, statusCode int, message string, code ...types.ErrorCode) {
	codeStr := ""
	if len(code) > 0 {
		codeStr = string(code[0])
	}
	userId := c.GetInt("id")
	_, preparedPluginRoute := c.Get(pluginruntime.ContextKeyRouteRequest)
	switch {
	case respondNovelAIError(c, statusCode, message):
	case preparedPluginRoute && RespondTaskPluginError(c, &dto.TaskError{
		Code:       codeStr,
		Message:    message,
		StatusCode: statusCode,
	}):
		// The task plugin wrote the error in its own protocol.
	default:
		c.JSON(statusCode, gin.H{
			"error": gin.H{
				"message": common.MessageWithRequestId(message, c.GetString(common.RequestIdKey)),
				"type":    "new_api_error",
				"code":    codeStr,
			},
		})
	}
	c.Abort()
	logger.LogError(c.Request.Context(), common.LogText("user %d | %s", userId, message))
}

// respondNovelAIError answers in NovelAI's own error shape on its image and
// account routes, with or without /v1, and reports whether it did: NovelAI
// clients read the message there, as for the errors controller.Relay writes.
func respondNovelAIError(c *gin.Context, statusCode int, message string) bool {
	_, novelAI := relayconstant.NovelAIPath(relayconstant.Path2RelayMode(c.Request.URL.Path))
	accountPath := strings.TrimPrefix(c.Request.URL.Path, "/v1")
	if !novelAI && accountPath != relayconstant.NovelAIUserSubscriptionPath && accountPath != relayconstant.NovelAIUserDataPath {
		return false
	}
	c.JSON(statusCode, gin.H{
		"statusCode": statusCode,
		"message":    common.MessageWithRequestId(message, c.GetString(common.RequestIdKey)),
	})
	return true
}

// abortTokenAuthMessage aborts a TokenAuth 401/403 failure first, then lets a
// uniquely owned native task route with meta.earlyNativeError customize only
// the JSON response body while keeping the host's HTTP status.
func abortTokenAuthMessage(c *gin.Context, statusCode int, message string, code ...types.ErrorCode) {
	codeStr := ""
	if len(code) > 0 {
		codeStr = string(code[0])
	}
	userId := c.GetInt("id")
	c.Abort()
	if !respondNovelAIError(c, statusCode, message) && !respondEarlyNativeAuthError(c, statusCode) {
		c.JSON(statusCode, gin.H{
			"error": gin.H{
				"message": common.MessageWithRequestId(message, c.GetString(common.RequestIdKey)),
				"type":    "new_api_error",
				"code":    codeStr,
			},
		})
	}
	logger.LogError(c.Request.Context(), common.LogText("user %d | %s", userId, message))
}

// invalidRequestStatus is the status of a request whose body could not be
// read or parsed: 413 when the body exceeds MAX_REQUEST_BODY_MB, else 400.
func invalidRequestStatus(err error) int {
	if common.IsRequestBodyTooLargeError(err) {
		return http.StatusRequestEntityTooLarge
	}
	return http.StatusBadRequest
}

func abortWithMidjourneyMessage(c *gin.Context, statusCode int, code int, description string) {
	c.JSON(statusCode, gin.H{
		"description": common.PublicErrorText(description),
		"type":        "new_api_error",
		"code":        code,
	})
	c.Abort()
	logger.LogError(c.Request.Context(), description)
}
