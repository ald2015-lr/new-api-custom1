package xunfei

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Spark answers over a WebSocket the gateway opens itself, so nothing else
// ends the reader and the connection of a handler that returned mid-answer
// because its client left.
func TestXunfeiConnectionClosesWithHandler(t *testing.T) {
	for _, tc := range []struct {
		name  string
		frame string
	}{
		{"answer waiting to be relayed", `{"payload":{"choices":{"status":1,"text":[{"content":"hi"}]}}}`},
		{"upstream silent", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			closed := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if !assert.NoError(t, err) {
					return
				}
				defer conn.Close()
				_, _, err = conn.ReadMessage()
				assert.NoError(t, err)
				if tc.frame != "" {
					assert.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte(tc.frame)))
				}
				_, _, _ = conn.ReadMessage()
				close(closed)
			}))
			defer server.Close()

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			_, stopChan, err := xunfeiMakeRequest(ctx, dto.GeneralOpenAIRequest{
				Model:    "SparkDesk-v3.5",
				Messages: []dto.Message{{Role: "user", Content: "hi"}},
			}, "generalv3.5", "ws"+strings.TrimPrefix(server.URL, "http"), "app")
			require.NoError(t, err)
			cancel()

			select {
			case <-stopChan:
			case <-time.After(5 * time.Second):
				t.Error("the reader is still running")
			}
			select {
			case <-closed:
			case <-time.After(5 * time.Second):
				t.Error("the connection is still open")
				server.CloseClientConnections()
			}
		})
	}
}
