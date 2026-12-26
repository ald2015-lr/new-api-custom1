package controller

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUpdateOptionRejectsRetiredFrontendTheme(t *testing.T) {
	response := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(response)
	context.Request = httptest.NewRequest(
		http.MethodPut,
		"/api/option/",
		strings.NewReader(`{"key":"theme.frontend","value":"classic"}`),
	)

	context.Set("role", common.RoleRootUser)
	UpdateOption(context)

	assert.Equal(t, http.StatusOK, response.Code)
	assert.JSONEq(t, `{"success":false,"message":"The Classic frontend has been removed. The theme can only be set to default","message_key":"The Classic frontend has been removed. The theme can only be set to default"}`, response.Body.String())
}

func TestGetStatusAdvertisesDefaultDashboard(t *testing.T) {
	previousMap := common.OptionMap
	common.OptionMap = map[string]string{}
	t.Cleanup(func() { common.OptionMap = previousMap })
	response := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(response)
	context.Request = httptest.NewRequest(http.MethodGet, "/api/status", nil)

	GetStatus(context)

	var payload struct {
		Success bool           `json:"success"`
		Data    map[string]any `json:"data"`
	}
	require.NoError(t, common.Unmarshal(response.Body.Bytes(), &payload))
	assert.True(t, payload.Success)
	assert.Equal(t, "default", payload.Data["theme"])
}

// slowClient is a client that does not take the answer until released.
type slowClient struct {
	http.ResponseWriter
	writing chan struct{}
	release chan struct{}
}

func (w *slowClient) Write(data []byte) (int, error) {
	w.writing <- struct{}{}
	<-w.release
	return w.ResponseWriter.Write(data)
}

// A setting is changed under the write lock, and every request that begins
// after that waits for it: one visitor with a stuck connection must not hold
// the read lock.
func TestSlowClientsDoNotHoldTheOptionLock(t *testing.T) {
	previousMap := common.OptionMap
	common.OptionMap = map[string]string{"Midjourney": "x"}
	t.Cleanup(func() { common.OptionMap = previousMap })
	for name, handler := range map[string]gin.HandlerFunc{"/api/status": GetStatus, "/api/midjourney": GetMidjourney} {
		t.Run(name, func(t *testing.T) {
			client := &slowClient{ResponseWriter: httptest.NewRecorder(), writing: make(chan struct{}, 1), release: make(chan struct{})}
			ctx, _ := gin.CreateTestContext(client)
			ctx.Request = httptest.NewRequest(http.MethodGet, name, nil)
			var request sync.WaitGroup
			request.Go(func() { handler(ctx) })
			<-client.writing
			free := common.OptionMapRWMutex.TryLock()
			if free {
				common.OptionMapRWMutex.Unlock()
			}
			close(client.release)
			request.Wait()
			assert.True(t, free)
		})
	}
}
