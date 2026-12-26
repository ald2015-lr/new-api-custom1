package common

import (
	"net"
	"time"
)

// NewSilenceLimitedDialer returns a dialer whose connections end after the
// other side has not answered at all for about the limit (on Linux; elsewhere
// only while they wait). Without it a connection that is lost without notice
// holds its request for about 15 minutes.
//
// A connection that waits for a long query or a slow model sends nothing, so
// the probes of the system have to show that the other side is still there. With
// the limit set, Linux cuts such a connection when the last answer is older than
// the limit and a probe is open, however few were sent: there must be several
// within the limit, or one lost packet ends a healthy connection.
func NewSilenceLimitedDialer(limit time.Duration) *net.Dialer {
	return &net.Dialer{
		Timeout: 30 * time.Second,
		Control: limitUnanswered(limit),
		KeepAliveConfig: net.KeepAliveConfig{
			Enable:   true,
			Idle:     limit / 3,
			Interval: limit / 5,
			Count:    4,
		},
	}
}
