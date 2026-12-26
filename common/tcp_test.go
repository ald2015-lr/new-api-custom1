package common

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// Linux cuts a waiting connection at the limit when a single probe is open. On
// a line that loses 5 % of the packets, one probe within the limit cut 42 % of
// the healthy connections within a minute, four cut none.
func TestSilenceLimitedDialerProbesSeveralTimesWithinTheLimit(t *testing.T) {
	for _, limit := range []time.Duration{15 * time.Second, 30 * time.Second} {
		probes := NewSilenceLimitedDialer(limit).KeepAliveConfig
		assert.True(t, probes.Enable)
		assert.Zero(t, probes.Idle%time.Second, "the system counts whole seconds")
		assert.Zero(t, probes.Interval%time.Second)
		assert.Less(t, probes.Idle+3*probes.Interval, limit)
	}
}
