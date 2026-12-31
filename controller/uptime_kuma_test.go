package controller

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Uptime Kuma sends each monitor's heartbeats oldest first.
func TestUptimeKumaStatusIsTheNewestHeartbeat(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/status-page/main":
			_, _ = w.Write([]byte(`{"publicGroupList":[{"id":1,"name":"API","monitorList":[{"id":7,"name":"down now"},{"id":8,"name":"up again"},{"id":9,"name":"no heartbeat"}]}]}`))
		case "/api/status-page/heartbeat/main":
			_, _ = w.Write([]byte(`{"heartbeatList":{
				"7":[{"status":1,"time":"2026-12-01 10:00:00.000"},{"status":1,"time":"2026-12-01 10:01:00.000"},{"status":0,"time":"2026-12-01 10:02:00.000"}],
				"8":[{"status":0,"time":"2026-12-01 10:00:00.000"},{"status":1,"time":"2026-12-01 10:01:00.000"}]
			},"uptimeList":{"7_24":0.66,"8_24":0.5}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	result := fetchGroupData(t.Context(), server.Client(), map[string]any{"url": server.URL, "slug": "main", "categoryName": "Status"})

	assert.Equal(t, UptimeGroupResult{CategoryName: "Status", Monitors: []Monitor{
		{Name: "down now", Uptime: 0.66, Status: 0, Group: "API"},
		{Name: "up again", Uptime: 0.5, Status: 1, Group: "API"},
		{Name: "no heartbeat", Group: "API"},
	}}, result)
}
