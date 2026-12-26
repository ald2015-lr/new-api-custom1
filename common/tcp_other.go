//go:build !linux

package common

import (
	"syscall"
	"time"
)

// LimitUnanswered needs Linux.
func LimitUnanswered(time.Duration) func(network, address string, conn syscall.RawConn) error {
	return nil
}
