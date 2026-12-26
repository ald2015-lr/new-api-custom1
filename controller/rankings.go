package controller

import (
	"errors"
	"net/http"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

func GetRankings(c *gin.Context) {
	result, err := service.GetRankingsSnapshot(c.DefaultQuery("period", "week"))
	if err != nil {
		answerRankingsError(c, err)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data":    result,
	})
}

func answerRankingsError(c *gin.Context, err error) {
	status := http.StatusBadRequest
	if errors.Is(err, service.ErrRankingsBeingPrepared) {
		// The web console asks again by itself after a 503, a few times.
		c.Header("Retry-After", "3")
		status = http.StatusServiceUnavailable
	}
	common.ApiErrorStatus(c, status, err)
}
