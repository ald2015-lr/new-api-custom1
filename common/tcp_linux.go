package common

import (
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// LimitUnanswered is a net.Dialer Control function: a connection ends when the
// other side has not acknowledged data for that long. Linux itself gives up
// after about 15 minutes only, and the request would wait until then. The system
// of the other side acknowledges for a program that is busy.
func LimitUnanswered(limit time.Duration) func(network, address string, conn syscall.RawConn) error {
	return func(_, _ string, conn syscall.RawConn) error {
		var optionErr error
		err := conn.Control(func(fd uintptr) {
			optionErr = unix.SetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_USER_TIMEOUT, int(limit.Milliseconds()))
		})
		if err != nil {
			return err
		}
		return optionErr
	}
}
