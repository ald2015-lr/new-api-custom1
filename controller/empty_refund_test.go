package controller

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Why a charge is not refunded stays with the site; a page of an older version
// still finds the field it reads.
func TestEmptyRefundScanKeepsTheReasons(t *testing.T) {
	for _, scan := range []*model.EmptyRefundScan{{Quota: 7, Skipped: map[string]int{model.EmptyRefundSkipAborted: 14}}, nil} {
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/user/empty_refund", nil)
		answerEmptyRefundScan(c, scan, gin.H{"scan": scan})
		assert.NotContains(t, recorder.Body.String(), model.EmptyRefundSkipAborted)
		var answer struct {
			Data struct {
				Scan map[string]any `json:"scan"`
			} `json:"data"`
		}
		require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &answer))
		if scan == nil {
			assert.Nil(t, answer.Data.Scan)
			continue
		}
		assert.EqualValues(t, 7, answer.Data.Scan["quota"])
		assert.Equal(t, map[string]any{}, answer.Data.Scan["skipped"])
	}
}
