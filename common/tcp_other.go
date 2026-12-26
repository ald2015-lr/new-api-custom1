//go:build !linux

package common

import (
	"syscall"
	"time"
)

// limitUnanswered needs Linux.
func limitUnanswered(time.Duration) func(network, address string, conn syscall.RawConn) error {
	return nil
}
